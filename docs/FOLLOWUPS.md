# Follow-ups

```mermaid
flowchart TD
    subgraph CoreVani["Vani Core (apps/Vani)"]
        VANI_RUN["Pipeline Runner"]
        VANI_EGRESS["internal/egress\n(SSRF Guard & CONNECT Proxy)"]
        VANI_DECIDE["internal/decide/jdtriage\n(4-slot JD Triage Fixture)"]
        VANI_KB["cmd/vani kb sync\n(rkb bank -> DevPrism)"]
        VANI_APPLY["Vani Apply (Extension & Mac App)\n(CAS Store & Native Messaging)"]
    end

    subgraph ManviIntegration["Manvi Ecosystem (devtools/Manvi)"]
        MANVI_EGRESS["Shared Egress Policy\n[Follow-up: Export Vetting + Dialer]"]
        MANVI_LLM["LLM Adapters (Gemini/Claude)\n[Follow-up: Route through egress]"]
        MANVI_PIN["go.work Local Checkout Pin\n[Follow-up: Version lockfile]"]
    end

    subgraph DecideEcosystem["Decide Module (nested decide/)"]
        DECIDE_ROUTER["Decision Router & Spend Caps"]
        DECIDE_JEV["decide/jev\n[Follow-up: Multi-slot & n8n support]"]
        DECIDE_LAPPI["decide/lappi\n[Follow-up: Unify DevCouncil copy]"]
    end

    subgraph DevCouncil["DevCouncil (devtools/devcouncil)"]
        DC_LAPPI["devcouncil/lappi\n[Follow-up: Replace with decide/lappi]"]
    end

    subgraph DevPrism["DevPrism Service"]
        DP_MCP["DevPrism --mcp\n(resume_gap_analysis & career_upsert_block)"]
    end

    subgraph ExternalServices["External Automation & Agents"]
        N8N["n8n-email-engine\n[Follow-up: Ledger event feed]"]
        LAPPI_AGENT["Lappi Daemon (qd.sock)\n[Follow-up: Train 4 triage families]"]
    end

    VANI_EGRESS -.->|Proposed Convergence| MANVI_EGRESS
    VANI_RUN --> MANVI_LLM
    VANI_DECIDE --> DECIDE_ROUTER
    DECIDE_ROUTER --> DECIDE_JEV & DECIDE_LAPPI
    DECIDE_LAPPI -.->|Unify Dependency| DC_LAPPI
    DECIDE_LAPPI --> LAPPI_AGENT
    VANI_KB --> DP_MCP
    N8N -.->|vani.event lines| VANI_RUN
```

## Stitch batches #228-#382 integration (2026-12-12, PR #383): what is left

Batches 2 and 3 (lanes integ2/* and integ3/*) landed through PR #383 on top of #301; competing PRs were resolved to one winner per group and the rest closed as superseded. Rejected: #376 (new `agg-<host>-scrape` / `emp-<host>-scrape` tokens re-key every re-ingested aggregator scrape into a second Live record with no migration, the misclassification it targets is already fixed for new records by #310's `Posting.SourceHost`, and it defers CarryOver until after the Duplicate event). Review-round fixes made in #383: `vani source verify <adapter>` accepted no argument; readiness save was unlocked and its error discarded; native-port short-deadline tombstones could wedge the reply window; a fast-clock sighting pinned `LastSeenAt` in the future and skipped expiry (`ledger.MaxSeenAhead`); `jarvisOwnerStrings` read Jarvis once per concurrent caller.

CI: GitGuardian flags PR #383 on `cmd/vani/windowreconcile_test.go` (commit 37bad62a, from #305): a CLI hint containing a synthetic board token, not a secret. The owner can mark it a false positive in the GitGuardian dashboard.

Verified in code, not fixed (larger, or a design call), by area:

Ranking / rankfit
- `NeutralizeSparedFit` fitter parity (integ7 rank-eval, ports #403): `rankfit.ItemFrom` leaves a zero-weight fit out of `logMatch`'s blend, and `feedback.ScoresOf` records `"fit_neutral": 1` for it so `ItemFromScores` does too. This is an additive key in the recorded `factors` map (an older reader treats the fit as unknown, as before); the owner should confirm the recorded-format change. Defaults are unchanged (`neutralize_spared_fit` still off). Not done: rescoring rows recorded under another fit mode (#412's `fit_mode` stamp).
- Digest ranking keyword part (integ7 rank-eval, ports #407): the digest now sets `RankContext.Target` and `Hits` through `jobinsight.TargetMatcher`; `BelowStaff` is still unset, and `vani jobs`' `insight.learn` keeps its own (cached) hit extraction beside the matcher (shared counting in `jobinsight.CountTargetHits`).
- Warm-order paths now read the kbmatch store through `newRankContext` (an rkb run bounded by `boundedKBContext` per `warmOrderFor` call when the store is non-empty); cost not measured.
- #304 legacy audit-cell names: `rankfitPoolCounts` does not map them to current cells (inferred; check `zero_pool_skipped` on a state clone before trusting a live fit). #304 also pools the current ledger, not the draw-time pool. #323 refuses calibration on held-out Brier/log-loss against raw p, so a well-calibrated backend gets none (by design). #345's per-stratum bootstrap intervals for mixed/dropped are not carried.

Triage / decide
- #267 (resolved by the #478 port, integ7 rank-eval): `eval.TeacherViewFor`, `backendRows`, `BuildTeacherDropProxy` and the reader agreement read domain_fit when the live weights' `UseDomainFit` is on (with `role_fit` fallback), and `SummarizeTeacherViewsFor` classifies from the same slot.
- #268 `relevance --what-if-triage` spends real OpenRouter money when opted in; not exercised live.
- Two opt-in knobs now address the seniority anchor (domain_fit and `neutralize_spared_fit`); once shadows pick a winner, remove the loser.

Pipeline / dedup / location
- #253 bumps `ledger.checkpointFormat` 1 to 2: the existing checkpoint is rebuilt from events.jsonl once, and the new fields are ignored by an older reader. Its legacy seeding treats any Posting-carrying, non-dropped event without `SeenAt` as a sighting; only `pendingreopen.go` writes such events today (it could set `SeenAt` explicitly).
- #320 policy change: an arriving employer posting whose identity link names an unworked Digested job-board record now stays Live (it was folded as a Duplicate) and is triaged again, which costs decision calls; the handoff completes in AnnotateNearDuplicates.
- `survivorPolicy.canDemote` still classifies the copy by key, not `SourceHost`, so a Digested, WorkedOn copy on an aggregator-lookalike host could be carried over as a job-board copy (untested). Legacy scrape keys with no SourceHost still classify by suffix (`pg:acme-dice-com-scrape:*` reads as Dice); a legacy-only fix is a possible follow-up.
- #366 changes Workday posting keys: `joburl.WorkdayPosting`, the extension `postingKey` and Swift `ResumePageKey.postingKey` now keep ID-bearing intermediate segments and the job-naming query (vectors: `workday_cases` in `extension/test/vectors/joburl.json`). Reads under main's old key are a fallback (applied.ts / Swift `legacyPostingKey`, vectors `legacy_posting_cases`) for resumes (`resume.ts runResume`, Swift `ResumeStore.match`) and review answers (`match.ts reviewHeld`); writes go to the new key only. Same-title requisitions shared main's key, so the fallback can hand one of them another's resume or review answer. Tab context needs no fallback (`chrome.storage.session` is cleared on an extension update). `workdaySegmentIsID` uses a fixed prefix list, so `IN-560001` reads as an ID and two routes of one posting may not fold (safe direction, untested). Fixed in the #440 port (integ7): an ambiguous main-era key (a stripped requisition ID or job-naming query) is no longer used automatically anywhere. `match.ts reviewHeld` holds such a review answer (Fill leaves it, AI autofill excludes it, the panel offers `heldReview` as Use); `resume.ts runResume` reads and Remove-deletes only the posting key, the page's own route key and a main-era key that differs from the posting key by percent-escapes alone (`sameIdentityMainEraKey`); Swift `ResumeStore.match` does the same and `ambiguousLegacyMatches` lists the rest. The ambiguous resume is offered for explicit reuse: popup `Reuse legacy` button (`resumeLegacyInfo`/`resumeUseLegacy`), the in-page offer's `legacy` action, and the Apply Kit "Use for this job" button; reuse copies it onto the posting key and leaves the shared binding. A legacy lookup that could not run (Mac app down) is said so on the row and the offer. Still open: a route-legacy read (old route keys that fold to the current posting key carry the requisition ID, so they are unambiguous: #477's `routeLegacyKeys`) is not ported; the Swift `ResumeStore.delete` still removes only the exact key (intended).
- #353 BambooHR rows carry city/state at listing time; an `exclude.locations` entry ambiguous as a country or US state (e.g. "Georgia") could drop before detail confirms the country (untested).
- #374: a literal requisition id copied into an unrelated company's template still counts as evidence for a terminal fold; the `agencyIndex.ensureRole` comment says a cross-employer shingle "cannot trigger folding" but the code removes it from the index.
- #383 review: cross-employer shingles are deleted from the agency index (`neardup_widen.go` `ensureRole`), so an employer-named repost of a posting whose description another employer in the same (role, country) shares cannot be matched. Fix is a bounded "ambiguous" bucket whose hits refuse staffing-name evidence but accept ATS-link, employer-mention or requisition-id evidence (index contract change).
- Still open from #301: the survivor reading is not rechecked inside the write transaction (neardupworked carryover).
- #329: a posting deferred while notes are paused gets one extra "notes paused" ledger event and is picked up by the main pass, not the relevance-ordered drain (by design). #287's alternative (notes after scoring, explains not counted against `advance_per_run`) was not evaluated.

Ledger
- A fast-clock sighting is now replaced when it is more than `ledger.MaxSeenAhead` (1 h) past the ledger's own clock at the fold (#383 review fix; it was the incoming event's `At`, which let a delayed event roll `LastSeenAt` back).
- Fixed (integ7, ports #410): a sighting that replaces a stored `FirstSeen` or `LastSeenAt` more than `MaxSeenAhead` past the ledger's clock is stamped `clock_repair: true` on `ledger.Event` (contract change, optional field, `SchemaVersion` stays 1, older readers ignore it). `fold` honours it, so live state, `Open`, `ReadSnapshot` and a `Reader` agree after real time passes the fast stamp, and `FirstSeen` is repaired with `LastSeenAt`. Only the ledger sets the marker (Append and AppendBatch clear a caller's value). Checkpoint format stays 2.
- Residual: the marker records that either timestamp was ahead, not which. When only `FirstSeen` was ahead and the repairing sighting is older than a valid `LastSeenAt`, the marker moves `LastSeenAt` back to it (live and replay agree). It needs a first event whose `At` ran fast while its `SeenAt` did not; not seen in the pipeline, which stamps both from one clock.
- CodeRabbit architecture note left alone: the downgrade readability of `SeenAt` for the old annotation reader (an older vani ignores the field and may not see modern sightings).

Sources / srcutil / page
- #316's page-challenge DOM signals (reCAPTCHA iframes, `meta refresh`, a "challenge" class) are a false-positive class; if status/final-URL plumbing lands later it must not treat them as walls on its own, nor run ahead of the size bound. The 795-line goneparity/badrowparity tests (#316) and about 400 lines of #368's were not ported to `srcutil.MarkBadRow` (coverage only).
- #368's removal of `failsBoardOnBadRow` (cmd/vani/boards.go) would reverse the documented "accepted as is" skip-and-count rule: owner decision. Dice's "no description" is now a bad row (ported).
- Himalayas approximate `totalCount` (treated as exact) is still open; any change must reconcile the 1% shortfall and `MaxGone` (10%) together (#375's 10% was not taken).
- #370's `RotateStarved` (family-fair interleave of starved boards) was not landed; wants evidence that one family's starved block crowds out others. #365's AIMD gate on Workday is redundant with the family pace (inferred, not measured).
- #367: Workday is the only rate-limit family (Oracle HCM, Eightfold, Avature, Recruitee and BambooHR were reverted for lack of recorded evidence); `maxStatedQuiet` stays 6 h and `maxFamilyPaceEvery` 2 s so a daily run still probes every host. `cooldown.json` gains an optional `families` map (version stays 1). One Workday tenant's 429 now cools the whole family for the run.
- #386 rejected: it repeats the #367 pacing changes reverted on purpose (24 h Retry-After, new families, a 10 s pace ceiling that lets a run spend about 3 h on Workday against the 38-minute bound), and its circuit breaker duplicates the family throttle and ends every Workday board for the run after one recovering burst (0/6 read vs 6/6; guard test `TestListBoardsFamilyRecoversAfterOneRequestsRetryBurst`).
- #383 review: Dice's search and detail stages each enforce their own 10% bad-row bound (`srcutil.Rows` in `dice.List` and in `DetailStep.Run`), and both add to `CountBadRows`, so up to about 19% can be skipped against an inflated total. Fix in `srcutil.DetailStep` (carry the search stage's skips via `NewRowsAfter`, stop re-adding counted rows); a contract change across adapters.
- `detailDrainWindow` (#351) is a mutable package variable that tests override; a future `t.Parallel()` would race.
- Two registries (`sources.AdapterSpec` and `cmd/vani.SourceRegistry`): a new ATS needs both, caught only by the parity tests. One robots.txt parser since integ7 (#510): `internal/sources/robots`, read by `page`, `site` and `resolve`. #348's `Windowed` capability for Dice and Adzuna is read by nothing.
- #322's `BoardFromURL` refuses a non-https URL, a port, userinfo, a URL over 2,048 or path over 1,024 bytes, and an extracted search over `MaxSearchLen` or with control characters (`sources.ErrInvalidBoardURL`, known=false; ported from #475 in integ7). `jobs ingest --save-search` now reports such a URL as invalid instead of saving it as a pg board.
- `jobs ingest --save-search` now maps Workable, Rippling and per-tenant pages to native adapters (#322); the base sent them to a pg board on purpose because the page URL keeps the filters. Owner to confirm.
- #363's Oracle HCM site verification is not taken: the candidate-experience site may answer 200 for any site path (unverified; needs one live check). #298's Workable shortcode path (`/<seg>/j/<4+ alnum>`) is not limited to Workable hosts (errs toward keeping links).
- `vani source verify` opens its own egress client for the probed host, outside `allowed_hosts` (manual, opt-in). A probe failing on a previously verified board does not quarantine it (existing design).

Boards / liveness / health
- Empty-board and lists-nothing thresholds stay at main's values (3 reads over 7 days); #305's 2 reads over 48 h was held back as an unexplained policy change. Owner decision.
- "Gone" duration: #305 wanted a gone reading to stick until a good read; #348 pins that not_found rolls off after 5 later non-404 attempts. The merge keeps #348's rule for records with a ring and `GoneSince` as the date and as the signal for ringless records. Owner call.
- #378's opt-in gone-board auto-expiry (`liveness.gone_404_auto_close`) is not ported (it was written against the pre-#348 health record and claims health version 2 for a different layout); a new engine rule that closes postings, so owner decision. Five boards are still gone, so their postings stay open. #382's configurable board share is not on the branch.
- Dead after the unified evaluator: `readBoardHealthView` / `boardHealthView` and `zeroCandidatesOf` were removed in integ24 (Ports #706's dead-code part; devmap dead plus `rg -uu`). Production callers of `untrackedOf` and `env.zeroBoardsOf` are still to be checked.

Privacy
- A standalone letterhead first or last name is not redacted unless it is in Jarvis or identifying-words.txt (main's behaviour; #228's generic word split was reverted). A proper fix lists name parts from the cover header's `name` key.
- `rkbresume`'s scrubber still truncates silently at `maxScrubItems` (256) instead of failing closed (`llmbackend` frameScrub does fail closed). `suggest` still reads Jarvis twice.
- #286's extension half (a second scrubbing layer plus a 15 s Jarvis read before every draft and job start) was not landed; owner decision.
- #609 (2026-12-15, not landed): its Swift half re-proposed a host-side copy of privacy.ts plus a Jarvis read on every fillReport append (declined in 60383af3); its extension half added a 30 s background contacts cache (a contact edited in the Mac app, or a Jarvis that broke, is not seen for up to 30 s) and a Jarvis read before every resume jobStart (the #286 shape; `vani jobs resume` already scrubs with Jarvis, resumecmd.go). Making Jarvis city/country identifying in the extension flips the pinned design in draft-suggest-jarvis-containment.test.ts (places stay usable as office options); the Go side already keeps them out of prompts and contacts choose (e7fd2386). Owner call if wanted.
- #610 (2026-12-15, not landed): automatic diagnostic capture after every Fill into an IndexedDB ring buffer, with no opt-in. The redacted snapshot keeps label-like text verbatim (h1-h4, button, legend, option) and aria-checked/aria-selected, so a Workday dropdown's chosen value (a button's text) and a self-ID or sponsorship choice are stored; the export check runs only at download and reads bank words, not Jarvis. Its in-memory disabledHosts cache in the background never sees a site turned off from the Mac app (AppModel.disable) until the worker restarts. Same class as #538's dropped live capture. The eval scorecard's `--baseline` delta could come back alone (its `mis_mapped` counter equals `wrong`).

Extension
- Bulk Fill rounds: a draft that takes a field during Fill's settle wait now reports `mutated` and keeps the rounds going (#423, integ7); the #387 note is closed.
- Bundle size: the crawler/scraper/LinkedIn/ingest modules now ship in the on-demand crawler.js (#454; #456's separate drafting.js was rejected). Measured on the combined integ7/all branch: content.js 432,041 B (421.9 KB), popup.js 174,759 B (170.7 KB), background.js 154,517 B (150.9 KB), crawler.js 160,370 B (156.6 KB), total of the four 921,687 B (900.1 KB), down from content.js 521.3 KB on main at ebe6540c. Ceilings: content 430 KB, popup 179 KB, background 159 KB, crawler 165 KB, total 911 KB.
- #296 picker (fixed in the #420 port, integ7): the picker sends `tabId` with `resumeInfo` and `resumePreview`; `background.ts popupResumeInfo` verifies the live tab still hosts the picker's job (top URL or a registered frame) before probing its frames, and the picker adopts the verified `info.key` for View, Choose and Remove, so a resume bound only under an embedded ATS iframe's key shows and is replaced under that key. A tab that moved on or closed is not probed; only the pinned key is read. Open (owner call, not ported from #420): `resumeGet` from an embed subframe still reads the embed URL first and the tab's page on a miss (#420 reversed it; that flips `sender-attack.test.ts` "regression against 4a53b96 for embed-URL frames"), and a Put or Remove of the top key does not retire a resume bound under another frame's key (#420's `retireShadowedFrameResume` deleted a binding the user had not seen; Fill can still read a stale iframe-keyed file ahead of a newly chosen top-key one). The popup's Choose waits for the row's in-flight read so it opens the picker with the verified key.
- Submit: each submitBegin issues an attempt id (#429, integ7), and confirm, markUnconfirmed and `submitClear {abort:true}` compare-and-set on it and on the owning frame; the local guard is kept. A field edit or a route change still sends no attempt id and clears whichever unconfirmed record the tab holds. An ancestor attribute change makes `confirmationFromMutations` read the ancestor's whole text (baseline covers pre-existing phrases). The confirmation poll reads every scoped document every 200 ms for up to 8 s; a body walk is now one getComputedStyle per element (#500). `confirmedInDocuments` is deprecated and test-only.
- Visibility: detail.ts `plainText` (JSON-LD descriptions) still keeps hidden elements (#325's tag-attribute skip was not ported); #340's `isHiddenLive` can empty a posting hidden behind a collapsed panel and drops `opacity: 0` text mid-fade; #328's `fillMulti` clears its own typed query on failure.
- UI: #270 may close the tooltip that `jumpToField` opens (scroll after focus; code reading only); #291's `.stack` scroll under `pointer-events:none` is not browser-verified; #292 deferred boot does not recheck `disabledHosts` when a recorded iframe navigated to another host; #278 left redundant focus-visible rules.
- #361 leaves `data-vani-draft` on an edited field, so it is not learned (the safer choice; learning edited drafts needs an explicit rule, not #381's strip-on-keystroke). Safari background `persistent: false` (from #352) was not taken.
- Cover letters reach the extension (fixed on integ7/ext-ui, ports #512 with tests from #417): Vani Apply binds a used letter under `CoverBinding.targets` (the posting keys of `job.url` and `job.applyURL`, the same reduction as `ResumeBinding`), which is what `cover.ts coverKey` asks with. `extension/test/vectors/cover-binding.json` is replayed by `cover-binding-vectors.test.ts` and `CoverBindingTests.swift`. Letters bound before the fix stay under the old job key, unread; use the letter again to rebind it.
- CodeRabbit architecture note left alone: the SPA confirmation fallback in background.ts is not bound to the submit's evidence.
- Escape (integ15/e-ui): #602's stack-wide Escape was not ported. It closed the open draft (an edited or still-running model draft is lost), Review's list, the scraped jobs and the newest notice (the "Mark applied" offer went without `AppliedFlow.dismiss`) whatever held focus. A layered Escape needs each layer to close only when focus is inside it, and to close through its own dismiss path (Not now, Discard), not `putNotice(key, null)`. The panel keeps main's Escape (minimise only).
- Fill outlines (integ15/e-ui): #605's move of the field marks from inline `style.outline` to an injected `<style data-vani-marks>` (adoptedStyleSheets when CSP blocks it) was not ported. It would let the page's focus ring show on a marked field and keep a page's own inline outline after `unmark`, but a page rule of higher specificity or with `!important`, or a SPA that rewrites `<head>`, would hide the review outline, and the CSP fallback is unverified in Safari. Revisit with fill reports or a WKWebView run on Workday and Greenhouse pages. Known small gap left by main: `unmark` clears a page's own inline outline on a field Vani marked.

macOS
- #285 fails open: JobMenu, RetriageSection, ModelSettingsSection and StoreErrorBanner act without confirmation when no `FeedbackCoordinator` is in the environment (production injects it in ContentView; test hosts such as JobsTabHost do not). It also routes every `AppModel.change` error to the topmost scoped sheet, and re-implements `ExclusionLists.fold` inline.
- CodeRabbit architecture note left alone: Jobs undo is keyed by company name.
- #293's scatter `accessibilityRepresentation` builds one Button per plotted point (bounded by the capped page), and its AccessibilityRegressionTests have never been run here. #354's Swift lane tests and the 18 UI tests were not run (UI needs `--ui`).

## Stitch batch #211-#266 integration (2026-12-12, PR #301): what is left

56 Stitch Loop PRs: 29 landed through PR #301 (7 topic lanes, best of each competing group), 24 closed as superseded with a pointer comment, 3 left open: #228 (its accent table drops 10 mappings and its scrubber rewrite conflicts with #235; redo on top of #301), and two contract changes that need the owner, #253 (ledger `Event.SeenAt` / `Record.LastSeenAt`, `checkpointFormat` bump) and #262 (exported `decide.NotAskedReason`, new `SlotReading` JSON field). Fixed in #301 before merging: #235's owner-string word boundaries let owner text glued by `_` or digits through the transport scrubber (now only an adjacent ASCII letter suppresses a match); #266 stopped counting outages on slot names with a dot.

Verified in code, not fixed (larger, or a design call):
- `cmd/vani/neardupworked.go` carryover: the survivor's triage is snapshotted in readWorkedOn and written later with no compare-and-set, so a reading the owner saves in between is overwritten (the #210 Major, still open).
- `internal/pipeline/neardup.go` agency path: the body-share check in agencyContainment runs only when the window Jaccard is below NearDupDuplicate, so a shared opening template skips it.
- `internal/pipeline/neardup_repair.go`: RepairWrongWayFolds checks ctx only before its scan.
- `internal/pipeline/reconcile_identity.go` markURLTwins: the demotion and child reparents are separate appendBatched writes; a failure between batches leaves a multi-hop chain (inferred).
- Folds made under the old place and agency rules are not reopened; the new guards apply to future folds only.
- `decide` / `internal/pipeline/runner.go` (#266): a later backend's structural NotAsked can overwrite an earlier auth detail; an answer whose every slot is a structural skip still returns ErrTriageUnavailable (inferred).
- Sources (#259): a malformed row repeated across pages or overlapping search terms bypasses ID dedup and counts toward paging progress and the Rows.Bad allowance (amazon, jibe, himalayas, tiktok, ziprecruiter, dice, ibm); jibe checks MaxGone against the processed prefix (both unreproduced).
- Privacy (#235, #242): `chooseContact` ignores a config load error (models are still not reached: contactModels fails on the same error); owner strings and identifying words shorter than 3 runes are not matched (deliberate: "US", "in"); Jarvis city/country values are not identifying words, so a saved city in a posting reaches Draft/Suggest prompts; ScrubPersonalShapes replaces URLs before emails (`x@www.example.invalid` becomes `x@[redacted]`).
- Privacy, reported by bots, not reproduced: a jarvis.json whose binary moved makes the Swift host forward no VANI_JARVIS_* and the CLI treats Jarvis as unconfigured (fails open); the extension's cached contactsUnsupported reply lives for the worker's lifetime; DraftingTests' `.suggest` case reads the real decision key from the Keychain.
- Extension submit (#221): post-redirect fallback frames are now scoped to the recorded origin, application key or a top-level redirect, hidden same-origin iframes are skipped, and a check finishing after submitConfirm no longer re-locks (#429, integ7). A frame registering mid-check is not asked; one registering early locks as unconfirmed (fails closed). The checkConfirm reply echoes the attempt id it was sent, so the binding is the background's CAS, not the reply.
- Extension frames (#222): the 120 s gate overlap and FILL_BUSY releasing the gate are fixed by session-backed fill leases (#580, integ11): heartbeats and live `stillFilling` probes renew a frame, a FILL_BUSY frame stays leased, and a lease ends at FILL_LEASE_MAX_MS (10 min) however often it is renewed. attachResume transport failures now offer Retry instead of "resume box gone" (#582). Still open: a registry-only frame failing with an unrecognised error can still get a non-idempotent resend.
- Extension fill (#213, #223, #226): `hasUploadedPreview` does not check visibility (now also used by submit readback); a native date select whose options appear after an earlier part is refused up front (fails closed). Fixed in integ11: hash-only navigation keeps connected uploads (#582), a slow preview on a non-Workday input is waited for before "refused" (#582), aria-radio Undo restores a prior pick or toggles an aria-pressed group off (#577), and a pressed state applied after 150 ms or by keyboard is captured (#577).
- Fixtures (#233): the sanitizer CLI does not remove names rendered elsewhere in page text: review any real capture by hand before committing it.
- Browser fixtures: `live.ts` now passes 38/38 locally and runs in CI's extension-browser-gate. On main (aa2ad67b) it stops at "popup loaded: not reached in 15000 ms" (not investigated). One dom.html check, "fill's trusted events (while the pass runs)", passed on some first-parent commits and failed on others in a dom.html-only runner (it passes in the branch's own live.ts run).
- Decision for the owner (#232): a plain "No" mapped to "No, I will not ..." on a legal question (sponsorship) is now filled but marked for review, where main filled it confidently. Kept because it fails safe; revert #232's gate and its choicemap test to go back.
- Submit confirmation (#221, CodeRabbit architecture review): a late reply can no longer confirm or relock a newer attempt (#429 attempt ids, integ7). Still open: the popup's 10 s redirect timer can write an unconfirmed lock when the landing page has no listener; a slow fallback frame can outlast a positive from frame 0.
- Fixture sanitizer: tag-finding patterns such as `<input\b[^>]*>` still end a tag at a `>` inside a quoted value, which could let a value slip past; event-handler and href/src stripping still match text inside quotes (over-strips only).
- Sources: `dice.go` starts its own row counter and also runs a detail step, so its listing count may be counted twice (same at the base commit).
- Local-only extension failures (also on main, not in CI): "no time left in the shared budget" and "a probe whose Delete failed stays tracked".
- The root `go.work` of the main checkout says `go 1.27.4`, but the local Manvi checkout now needs 1.27.5, and it has drifted past the `scripts/deps.lock` pin (e599aaa5), which is why `cmd/vani TestProviderWithoutTableMetersAtConfiguredRates` fails locally (CI builds against the pin and passes).

## Stitch backlog integration (2026-12-11, PR #210): what is left

164 Stitch Loop PRs: 90 merged through PR #210 (11 topic lanes, best of each competing group), 74 closed as superseded or duplicate with a pointer comment. Fixed before merging: the transport scrubber leaked a contact's local part when an owner header string overlapped it (`internal/decide/llmbackend/scrub.go`).

Owner decisions carried in:
- #60 manifest `host_permissions` for 18 hosts (background fetches without CORS limits).
- #116 listing-time drops before the description is read (both bots flagged it against Rule 7).
- #98 automatic scrape expiry closes postings: check the configured window before installing.
- #195 changed an expectation in `extension/test/spa-url.test.ts` (one extra lookup from a cross-origin frame).
- Extension bundle ceilings raised (content.js about 491 KB) instead of trimming.
- Tests edited during the merge for #158, #187, #145, #208 and #177.
- `TestCDPRealChromeSetDensityVarsAndNavigate` skips on hosts where non-root Chrome cannot start its sandbox (the hosted Ubuntu runner).

CodeRabbit's review of #210 (head 33410025) left 136 findings open (46 Major, 82 Minor, 8 Trivial), not verified one by one. Per-lane open findings are in each lane's report, summarized in the PR. By file, most severe first:

- `cmd/vani/boardhealth.go`: Minor (L418-419) Preserve an authoritative empty stale-board set.
- `cmd/vani/dropshadow.go`: Minor (L100-100) Do not suppress shadow candidates using truncated descriptions.
- `cmd/vani/jobscmd.go`: Minor (L440-440) Keep the snapshot and hydrated bodies in the same generation.
- `cmd/vani/jobsserve.go`: Minor (L141-142) Preserve successful writes when response enrichment fails.
- `cmd/vani/lazyscorer.go`: Minor (L22-22) Apply the reloaded scorer ceiling when it inherits `advance_concurrency`.
- `cmd/vani/neardupworked.go`: Major (L433-433) Recheck the survivor reading inside the write transaction.; Minor (L413-413) Restrict carryover to job-board copies.
- `cmd/vani/runwire.go`: Major (L193-193) Apply visibility checks to the notes drain.
- `cmd/vani/scrub_transport_test.go`: Trivial (L228-228) Exercise the real resume prompt builder.
- `cmd/vani/semanticwire.go`: Major (L413-419) Replace the quadratic warm-up sort.; Major (L423-427) Reserve warm-up capacity for digested board postings.; Minor (L451-464) Merge cache updates from the CLI and daemon.
- `extension/src/background.ts`: Major (L584-584) Prevent a second submit request from replacing the active waiter.; Major (L404-406) Do not reuse job notes across postings on the same origin.; Major (L1082-1082) Let contact operations recover after Jarvis configuration is repaired.; Major (L593-604) Do not unlock an unresolved submit when the redirect takes longer than 15 seconds.; Major (L551-551) Settle only the submit attempt that the confirmation check observed.; Minor (L382-384) Use the memory copy after a failed session write.
- `extension/src/bank.ts`: Major (L563-564) Keep the literal capture ahead of its canonical sibling.
- `extension/src/contacts.ts`: Minor (L117-117) Do not use a review-only country as a confident phone-country hint.
- `extension/src/content-boot.ts`: Minor (L54-54) Restore the on-page listener when the applicant enables the site.
- `extension/src/content.ts`: Major (L2382-2382) Do not clear the submit lock on Fill’s own input events.; Major (L2724-2724) Return the confirmed result before looking up the Applied offer.; Major (L2697-2697) Revalidate the application after acquiring the submit lock.; Minor (L2353-2353) Announce field status after replacing the tooltip.; Minor (L2612-2612) Expire the frame’s submit lock as well as the background lock.; Minor (L2719-2719) Check the child document during the confirmation wait.
- `extension/src/crawler.ts`: Minor (L853-854) Keep Workable shortcode URLs eligible for detail fetching.; Minor (L1062-1062) Keep the deadline active while a page load is pending.
- `extension/src/detail.ts`: Minor (L432-432) Check CSS declarations before dropping job text.
- `extension/src/entries.ts`: Major (L241-241) Keep section-specific answers distinct when deciding which entries to add.
- `extension/src/extract.ts`: Major (L1081-1081) Prevent separate repeat groups from reusing answer keys.
- `extension/src/fill.ts`: Major (L1467-1470) Restore the month when a later date part fails.; Major (L1267-1267) Verify the requested date part, not just a changed value.; Minor (L2647-2647) Map contact values to native select options before filling.; Minor (L1261-1261) Prefer the displayed day over an option’s internal value.; Minor (L1663-1663) Restore the calling code when the number write fails.; Minor (L1890-1890) Check that the value survives dialog dismissal.; Minor (L1858-1858) Keep an empty split-date list eligible for the next round.
- `extension/src/frames.ts`: Major (L160-164) Chrome 102+ disconnect rejections bypass the failure path and resend the operation.
- `extension/src/iframes.ts`: Major (L91-94) Tie iframe confirmation to the submit attempt.
- `extension/src/jobinfo.ts`: Minor (L274-274) Include the description fallback in the cache key.
- `extension/src/legal.ts`: Minor (L168-168) Avoid quadratic scans of long posting tokens.
- `extension/src/match.ts`: Major (L106-106) Reject caveated options in the verbose yes/no fallback.
- `extension/src/pageui.ts`: Minor (L462-462) Reserve a separate budget for the wording pass.
- `extension/src/picker.ts`: Major (L184-184) Keep resume actions bound to the displayed job.
- `extension/src/polarity.ts`: Major (L95-95) Do not propagate a canonical answer from a contradictory sentence.
- `extension/src/relevance.ts`: Minor (L148-148) Preserve sentence boundaries for skill vetoes.
- `extension/src/searchmemo.ts`: Minor (L83-83) Retry the pending save before returning from `remove`.
- `extension/src/submit.ts`: Major (L335-335) Do not treat a `#confirmation` route as proof that an application was sent.; Major (L184-184) Do not confirm a submission from hidden template text.; Minor (L98-98) Refuse a new reservation rather than evicting a live submit lock.
- `extension/src/tracker.ts`: Minor (L793) Clear `wired` membership when pruning a root.
- `extension/test/content-boot.test.ts`: Minor (L108-108) Return a settled reply from the cross-origin test stub.
- `extension/test/fill.test.ts`: Minor (L198-198) Do not retain a resolved failure in the final outcomes.
- `extension/test/fillreentry-deadframe.test.ts`: Trivial (L117-118) Settle the mocked fills before teardown.
- `extension/test/popup-a11y-labels.test.ts`: Trivial (L17-17) Match complete attribute names in the labeling guard.
- `extension/test/popup-contacts-concurrency.test.ts`: Minor (L205-205) Remove the machine-speed limits from the concurrency tests.
- `extension/test/popup-scoped-state.test.ts`: Trivial (L142-142) Connect the fake nodes to the document's focus state.
- `internal/draft/draft.go`: Minor (L674-678) Keep ordinary work-history prose draftable.
- `internal/jobview/cand.go`: Minor (L96-97) Preserve effective slots when reconstructing candidates.
- `internal/pipeline/exclude.go`: Major (L117-117) Check body availability before an immediate reopen.
- `internal/pipeline/neardup.go`: Major (L1064-1065) Do not fold a broader location list onto a narrower survivor.; Major (L1258-1258) Do not mark a transferred reading current for different input.; Major (L1258-1258) Limit `CarryOver` to digested job-board copies.; Major (L1635-1645) Check the similarity deadline while building the employer vector list.; Major (L1223-1223) Require evidence that an unrelated-company match is the same opening.; Minor (L1549-1551) Preserve a semantic-only candidate when the lookup is skipped.; Minor (L824-825) Do not split a demotion from its promised same-batch reparents.; Trivial (L453-455) Reuse the place parsed during setup.
- `internal/pipeline/neardup_digested_semantic_test.go`: Minor (L35-35) Make the open-priority test independent of scheduler delays.
- `internal/pipeline/neardup_digested_test.go`: Minor (L225-232) Test budget exhaustion without expiring the stage.
- `internal/pipeline/neardup_place.go`: Major (L170-170) Check explicit remote scopes before accepting a place fit.; Major (L276-276) Do not infer a second city from a repeated state name.
- `internal/pipeline/neardup_rank.go`: Minor (L98-98) Validate semantic candidates against the final employer outcomes.; Minor (L58-58) Preserve open-posting priority through recursive decisions.
- `internal/pipeline/neardup_repair.go`: Major (L124-126) Refresh owner-work protection before judging a repaired posting.
- `internal/pipeline/neardup_test.go`: Trivial (L573-573) Set the worker count in the concurrent pre-warm test.
- `internal/pipeline/neardup_widen.go`: Major (L284-284) Bound related-company lookup work before applying the candidate cap.; Minor (L1033-1033) Do not let ineligible agency hits suppress the full-text probe.
- `internal/pipeline/notesdrain_test.go`: Minor (L170-170) Base the concurrent bound on actual explainer calls.
- `internal/pipeline/prescore_overlap_test.go`: Minor (L486-486) Close the ledger after each benchmark iteration.
- `internal/pipeline/readcache.go`: Minor (L124-127) Include the escalation model in cache compatibility.; Minor (L146-146) Keep stored description hashes synchronized before using this fast path.
- `internal/pipeline/reconcile.go`: Major (L459-459) Refresh the scrape sighting when a rescrape takes an earlier branch.; Minor (L297-297) Resume unfinished reparenting when reconciliation is retried.; Minor (L696-696) Retry exact twin demotions after the employer record commits.
- `internal/pipeline/reconcile_identity.go`: Major (L45) Keep job IDs when folding Workday routes.; Minor (L260-260) Make exact-identity selection agree with wrong-way repair.; Minor (L286) Reparent children when a shared URL changes the survivor.
- `internal/pipeline/reconcile_revive.go`: Minor (L151-151) Recheck exact identity when the original survivor returns.; Minor (L106-106) Include duplicate links written earlier in the same listing.; Minor (L170-170) Make an interrupted retarget resume its child rewrites.
- `internal/pipeline/retriage.go`: Minor (L78) Exclude structural skips from the stored-reading fallback.; Minor (L588) Preserve structural-skip metadata before classifying stored answers.
- `internal/pipeline/run.go`: Major (L173) Let healthy triage continue after a notes-service failure.
- `internal/pipeline/runner.go`: Major (L86-87) Parse structural reasons separately from backend metadata.
- `internal/pipeline/triagestep.go`: Minor (L118) Let a dropped posting leave the single-client queue when cancelled.
- `internal/pipeline/visibility.go`: Minor (L121-122) Do not treat an expiry deferral as a new sighting.
- `internal/posting/source.go`: Minor (L84-85) Do not infer aggregator identity from a lossy hostname slug.
- `internal/resume/pool.go`: Major (L314-314) Wake all queued callers when crash backoff leaves no workers.; Minor (L190-193) Pass a freed-slot notification to the next waiter if its recipient cancels.; Minor (L312-312) Count an evicted worker until its cleanup completes.
- `internal/resume/pool_test.go`: Minor (L524-525) Assert concurrency without requiring a fixed wall-time ratio.; Minor (L402-402) Use a barrier to force four worker processes before testing cleanup.
- `internal/rkbresume/build.go`: Minor (L421-421) Do not accept redaction text as a posting keyword.
- `internal/rkbresume/render.go`: Minor (L117-117) Keep local owner-edit validation compatible with existing keywords.
- `internal/sources/apple/attack_test.go`: Minor (L66-67) Synchronize cancellation before enforcing this count bound.
- `internal/sources/ashby/graphql_test.go`: Minor (L416-416) Synchronize the request counters.
- `internal/sources/bamboohr/bamboohr.go`: Major (L296-296) Retain an annotation-backed record before dropping the row.; Major (L366-366) Do not apply location exclusions before reading the country.
- `internal/sources/eightfold/eightfold.go`: Major (L582-582) Preserve a count floor when later pages shrink.
- `internal/sources/himalayas/himalayas_test.go`: Trivial (L588-588) Make this test depend on search-side GUID normalization.
- `internal/sources/oraclehcm/oraclehcm.go`: Minor (L419-419) Stop new fetches when a worker reports a terminal rate limit.
- `internal/sources/oraclehcm/oraclehcm_test.go`: Minor (L823-824) Synchronize cancellation before checking the request count.
- `internal/sources/page/page.go`: Major (L264-264) Do not reject valid short security postings on keywords alone.
- `internal/sources/page/robots.go`: Minor (L81-82) Check the live host throttle before returning cached robots policy.
- `internal/sources/page/robotscache.go`: Minor (L157-158) Detach the flight when its last waiter cancels.
- `internal/sources/srcutil/detailrun.go`: Trivial (L375-375) Bound dispatched work as well as active fetches.
- `macos/Sources/VaniApply/AppModel.swift`: Minor (L731-732) Apply the revision guard to backup state and notices.
- `macos/Sources/VaniApplyKit/BankStore.swift`: Major (L221-221) Preserve the previous backup if the incoming write fails.
- `macos/Sources/VaniApplyKit/Contacts.swift`: Minor (L204-204) Give catalog imports a batch-sized execution budget.
- `macos/Sources/VaniApplyKit/JobListPresentation.swift`: Minor (L70-70) Retain singleton groups for off-page role lookup.
- `macos/Sources/VaniApplyKit/NativeLanes.swift`: Minor (L67) Expire short contacts requests before they start.
- `macos/Sources/vani-apply-agent/main.swift`: Minor (L123-125) Include keychain preparation in the contacts deadline.
- `rkb/cdp.go`: Minor (L405-405) Apply the deadline to the pipe write.
- `rkb/fit.go`: Minor (L212-213) Continue searching when only the midpoint matches an endpoint.
- `rkb/lint_bench_test.go`: Minor (L15-15) Use valid claim IDs in the benchmark fixture.
- `rkb/setup.go`: Major (L315-315) Use a checksum source that covers the selected Go archive.
- `rkb/setup_test.go`: Minor (L443-443) Pass the record path to fake Git as data.
- `rkb/texconv.go`: Minor (L289-289) Preserve TeX escapes from imported hyperlinks.
- `rkb/util.go`: Minor (L201-201) Key the cache by the compiled pattern text.
- `scripts/stitch-upload.sh`: Major (L40-40) Pass the configured workspace explicitly to Stitch.; Minor (L75-75) Keep the upload bound to the previewed workspace.; Minor (L60-60) Interpret the upload limit as decimal MB.; Minor (L56-56) Archive the commit named in the upload description.

CodeRabbit architecture notes on #210:
- **Major** — Restore Previous Bank unconditionally replaces the live bank with the saved snapshot. The lock serializes the operation but does not check the revision the user chose to replace or preserve the displaced answers. A browser capture or desktop edit committed after import, including one committed just before Restore acquires the lock, is lost if it exists only in the live bank. Settings i
- **Minor** — BankStore publishes the replacement backup before committing the live import. If the second write fails or the process stops between writes, the live bank stays intact but the previous recovery point has already been overwritten. Conversely, restore reports success after replacing the live bank even if deletion of the consumed backup fails; a later refresh can offer the same stale rest
- **Minor** — Browser Review now relies on contact lookup to build its local redaction set. An “unsupported, no Jarvis owner” result cached before setup can still authorize Review to proceed with an empty Jarvis contact map after setup, without consulting the live host. The base already cached that result for Fill get and choose, but did not give it this Review role. Existing bank and pattern filter
- **Minor** — Unlike the base, the background worker caches any unsupported response for list and put as well as get and choose. After Jarvis setup or repair, popup refresh and ordinary contact writes can still be refused without reaching the now-capable backend. Fixing Review’s redaction prerequisite alone would not restore these operations. The background worker must let contact management revalid
- **Minor** — Chrome now abandons the shared port after four unreplied writes time out by default, even with unrelated live work still on it. Backoff drains unwritten calls into one host process per message without the port’s four-in-flight admission limit. This broadens a stalled host’s local failure scope and allows a burst of independent processes to contend for the same store. Already-written mu

## Board reliability (2026-12-06, branch `harden/board-reliability`): what is left

The owner's report: run `20261206T163000.062Z-15885` had 16 failed boards of 734. Eight had left
their ATS, seven were Workday 429s, one was Himalayas' 429. Fixed in code: CHANGELOG, 2026-12-06.
Watchlist changes made that day (verified moves): Apollo.io to `ab:apollo`, Social Discovery Group
to `tm:sdg`, Chroma to `pg:chroma-careers`; `gh:comet` removed (board closed). Left, each one the
owner's decision:

- **Himalayas cannot be read without a key most days.** The keyless allowance is shared by every
  keyless caller and was spent on 2026-12-02..06 (no good read since 2026-12-02 19:08 UTC; the 429
  on 12-06 said Retry-After 22874 s, to 00:00 UTC). Himalayas' docs (read 2026-12-06) offer a free
  key: `Authorization: Bearer hml_…`, 60 requests a minute, 10,000 a UTC day. A key is a new
  secret: registration by the owner, a Keychain item, the env variable and the app's pass-through,
  as Adzuna's. Not built. Also not changed: `search` treats `totalCount` as exact while the docs
  call it approximate, so a page that adds nothing just short of it is `ErrShape` (not seen live).
- **Himalayas' first clean read may fail its run once.** With the `_` address read, the first read
  that has no unreadable row is the first that can close postings; those whose 14-day hold has
  already ended would close together as a mass death, which marks the run failed. Inferred from the
  reconcile rules, not observed.
- **Dice closes postings that come back.** Of Dice postings closed 2026-11-24..30, 42% were listed
  again later (Greenhouse: 8%), after a median 67 h away; 1,880 Dice postings closed in the 7 days
  to 2026-12-06. The read is not short (13,228 of 13,230 counted rows on 2026-12-06), so the search
  results themselves move. Not proven that the postings were open in between: `get_job_details`
  answers for a closed one too. Options: a longer ordinary hold for boards read by search (7 days),
  or folding Dice as a window (14 days). Both are engine rules.
- **ServiceNow lists nothing.** `sr:ServiceNow` went from 270 postings to 0 on 2026-12-03; 226
  postings are held and close about 2026-12-17. Its jobs are on `careers.servicenow.com/jobs/` (931
  on 2026-12-06), where filtering and paging run in the browser, so `pg`, `av` and `fd` cannot
  read it. A sitemap-driven adapter would be a new board type (a contract change). Unknown: whether
  the site's bot check answers a fetch through `egress.Doer` (it challenged a plain fetch).
- **Boards still gone, not removed:** `ab:genmo`, `ab:featherlessai`, `gm:superblocks`, `gh:xai`,
  `gh:abnormalsecurity`. xAI's jobs are on Greenhouse board `spacex` (3,363 postings, no filter that
  picks out xAI). Abnormal's careers pages list as `pg` boards (17, 1 and 35 links) but each title
  comes out with the site's suffix and no location. No new home was found for the other three.
  Their stored postings stay open until the board is removed.
- **Remote OK's earlier marks: fixed (integ3/liveness, from #363).** A windowed listing now turns a
  true-mass mark it finds on a posting it leaves out into an expected closure (`pipeline.absenceEvent`,
  test `TestWindowDowngradesLegacyMassMarkToShortDead`), so those postings close as `ShortDead` when
  their hold ends and no longer fail the run. Unreadable-rows marks keep their cause.
- **Workday 429s are not addressed.** They began 2026-12-02 02:11 UTC (22 to 38 boards a run, 7 on
  12-06) with no change in Vani's request pattern. A rate-limited board mostly stays limited on the
  next run whatever the gap, so no pacing change was made. Only `wd:kla/Search` is stale.
- **ZipRecruiter's MCP server refuses this Mac.** `initialize` answers HTTP 403 (429 when asked
  again within a minute). Cause not found; no `zr` board is on the watchlist.
- **Windowed sources' report hooks are now covered end to end (integ3/liveness, from #363).**
  `TestReadBoardsWiredWindowedReportHooks` drives `readBoards` through a `srctest` Doer for Remote OK,
  ZipRecruiter, Dice (`posted_within_days`) and Adzuna (`max_days_old`) and asserts the windowed fold.
- **Other APIs that answer an unknown board as an empty one are not marked.** Only SmartRecruiters
  was checked and marked (`UnknownCompanyReadsEmpty`).

## Windows portability (2026-12-03, branch `win/portability`): what is left

Windows is compiled, not supported (RUNTIME.md). These were found by complete Go-suite runs on one
Windows 11 host. Not fixed on the branch (decided by Fable, delegated by the owner):

- **jobs serve rereads every request on Windows.** `statChange` has no Windows implementation
  (`cmd/vani/filestamp_other.go`), so `stampOf` never trusts a stamp and nothing is reused. That is
  correct, only slower. A fix needs the change time, which `os.Stat` does not give on Windows
  (`GetFileInformationByHandleEx`, FileBasicInfo, through a lazy kernel32 call), plus the identity from
  `internal/fileid`. Failing: `TestFileStampSeesEveryChange`,
  `TestJobsServeKeepsTheReadAndAnswersAsTheCommand`.
- **Run-history prune can fail with "Access is denied" under concurrent finalises**
  (`TestConcurrentFinalisesStayBounded`; `pruneRunHistory`, `cmd/vani/runhistory.go`). Several
  writers prune the same record, and `os.Remove` gets ERROR_ACCESS_DENIED. The likely cause is a
  delete already pending from another remover (inferred, not reproduced). Reproduce it on Windows
  before changing anything: the same error is also what a real permission failure gives, so it must
  not simply be read as "already gone".
- **agentcli's tree kill on Windows has not been run there.** The job-object kill
  (`internal/agentcli/proc_windows.go`) and `TestRunProcessCancelKillsTheCLIsChildren` pass on macOS
  and cross-compile. Still to do: run `./internal/agentcli` on Windows, and once against a no-op
  `ownGroup` to see the test fail.
- The other failures still open on Windows (atomicfile host limits, the pipeline NearDup deadline
  tests, unclassified ones) and the per-run numbers are listed in the local pass report, not here.

## Job boards: ZipRecruiter, Dice, Adzuna and the Indeed skill (2026-11-25): what is left

The owner asked for Indeed and the other boards the ATS adapters do not reach, LinkedIn excluded.
Built: `zr` and `dc` (the boards' own MCP servers, through `internal/sources/mcphttp`), `ad` (the
Adzuna API with the owner's key), `skills/indeed-to-vani` (Indeed's Claude-only connector feeding
`vani jobs ingest`), windowed listings (`pipeline.ReconcileWindow`), and source attribution
(`posting.SourceOf`: digest, `jobs show`, jobs row, Jobs tab, extension). Fable reviewed the design.
Left:

- **Live run through Vani's own egress not done.** The build container reaches the internet only
  through an HTTPS proxy, and egress resolves DNS itself, so `vani run-once` could not reach any
  host there. The `zr` and `dc` adapters were run live on 2026-11-25 through a proxy-aware client
  standing in for egress: `zr` listed 10 postings (Austin, TX, 7 days; two identical runs), `dc`
  listed 22 with full descriptions in 30 s. Run once on the Mac:
  `VANI_NO_KEYCHAIN=1 vani run-once --list-only --no-digest --board zr:ziprecruiter --board dc:dice`.
- **Adzuna not verified with a key.** No key could be given to the build session. Unknown: the
  real 200 shape, a page past the end, whether `redirect_url` carries a per-search token (an advert
  already stored keeps its first link, `adzuna.Options.Stored`, so that cannot churn the ledger; an
  old link that stops redirecting would show as a dead link), whether salaries are always annual,
  whether `count` is exact (a walk may end within a hundredth of it, at least one; more fails the
  board), and the free tier's real limits. The first live run is the test.
- **Swift not compiled.** The build container has no Swift toolchain. Changed: `Drafting.swift`
  (`VaniConfig.hasAdzunaBoard`, the `adzuna-api-key` read and pass-through), `ScheduleAgent.swift`
  (restart when the first `ad` board is added), `Watchlist.swift` (board names), `JobRow.swift`,
  `Jobs.swift`, `JobsView.swift` (the "via Dice" label), and tests `AdzunaKeyTests.swift`,
  `JobRowTests.swift`. Run `swift test` in `macos/` and build the app.
- **Indeed skill not run.** The connector is not attached to the build session, so its tool names
  and result fields (the job key `jk`) are the ones Indeed's docs and the connector directory
  give, not observed. Also unverified: that Claude Code, signed in with the claude.ai account, sees
  the claude.ai Indeed connector. Indeed's terms do not say whether connector results may be kept
  outside the conversation. Ingested Indeed jobs are a partial listing and never age out: re-run
  the skill to refresh them.
- **ZipRecruiter's reach varies and its rows have no text.** A search serves 10 to 30 rows (a
  filtered search repeated its second page from offset 10 on). Rows carry no description, so they
  rank on title, pay and role alone and are "kept without a check" by triage. `PostedAt` is derived
  from `days_ago`; if ZipRecruiter rolls it over away from UTC midnight, it can move a day between
  runs (a field update, not a re-triage). Benefits are left out (they would re-triage on reorder).
  Without a `country` filter no pay line is written. Its terms footing is the weakest (docs/LEGAL.md).
- **Dice re-reads on schedule only.** A stored Dice posting is re-read on its turn in the 30-day
  refresh cycle, never because `modifiedDate` moved: the ledger keeps a posting's first `UpdatedAt`
  when its text is unchanged (`refreshFields` ignores it), so a moved date would read as changed on
  every later run. A Dice edit reaches the ledger within 30 days. SmartRecruiters compares the stored
  posting's dates the same way (`releasedDate`), so it may re-read unchanged postings each run; not
  measured, not changed here.
- **Survivor ranking unchanged.** A job-board copy seen before the employer's own posting stays the
  survivor (true for `hm` and `ro` before this). Making an employer key always win is not safe as a
  one-line rule: an already-digested job-board survivor would leave the employer record live and
  digested twice, settled survivors could flip, and rule 1 (shared link) would disagree with rule 2
  (shared requisition id). A safe version applies only to non-terminal, unprotected job-board
  records, mirrors rule 1, and is tested against the identity oracle.
- **Fable's review (2026-11-25), fixed before landing:** the Adzuna key could reach another host as
  a redirect's Referer and that host's body could stand in for the listing (now an explicit
  Referer, and an answer from any other address is refused, `adzuna.ErrRedirected`); one unreadable
  row folded a windowed board as unreadable, which could turn a later clean read into a mass failure
  (a windowed board now always folds as a window, warning about the rows); company-less adverts
  counted as bad rows could fail an Adzuna board every run (now skipped and counted, `NoCompany`);
  Dice and Adzuna let a later page's smaller total end a walk early (page 1's count now holds);
  Adzuna failed whenever an advert was posted mid-walk (now tolerated within a hundredth, as Dice).
- **Mass-held line on windowed boards.** While a windowed board's absent postings are held, the run's
  mass-held attention line names it, which for ZipRecruiter is most runs. Accurate, not a failure.
- **Baseline failures as root.** In the build container (uid 0) these fail before and after the
  change: cmd/vani `TestWatchlistRemoveLeavesATombstone`, `TestLastJSONModeZeroIsNotInvented`,
  `TestTeacherFreezeWritesOnceAndRefusesThinOrBrokenLabels`; `internal/mcpstdio` `TestStartFailures`;
  greenhouse `TestUnreadablePayFileIsLeftInPlace` (root reads "unreadable" files), and cmd/vani
  `TestJobsRetriageErrors`, `TestDaemonIdentityAccessDeniedIsNotLive`, `TestProcessExistsEPERMIsNotAlive`
  (root never gets EPERM) and `TestEveryOfferedModelIsServedByTheLinkedManvi` (the pinned Manvi has
  no Gemini 4 Hydrogen entry); all nine fail on a clean checkout of the parent commit too.

## Agent CLI: `vani mcp` (2026-11-18): what is left

The owner asked for CLI access to the app and tools for agents, "as sometimes MCP is unreliable".
They delegated the scope to Fable ("ask fable and proceed"). Fable chose a read-only `vani mcp`
bridge to the local gitpulse-mcp and devmap servers, plus the docs (skill: "App actions from the
CLI", "When MCP is down"). It deferred the items below.

- **One stdio MCP transport.** `internal/mcpstdio` is the third stdio JSON-RPC client in the
  repository, beside `internal/resume/client.go` (DevPrism) and `internal/sources/page/mcp.go`
  (lightpanda).
  - Fable approved moving resume's transport into it, but only if `internal/resume/client_test.go`
    passed unmodified. It cannot: those tests are white-box. They swap `c.p.stdin`, build a
    `ringBuffer`, and call `p.cancel()` and `p.cmd.Process.Kill()` on the private `proc`. So the
    bridge got its own client, built so convergence is a deletion.
  - Folding resume onto `mcpstdio` needs the owner's leave to move those tests to the package
    they test. Its exported surface and error strings stay.
  - resume and `mcpstdio` differ on purpose in two places. resume accepts -32601 at `initialize`
    (DevPrism has none), so it would keep that as an option. `mcpstdio` keeps `tools/list` empty
    lists, which resume's `hashTools` refuses.
  - page/mcp.go has different kill semantics (`maxUnread`, a private working directory). Fold it
    in after resume.
- **Schedule on/off from the CLI.** Every other app action has a CLI form (the skill lists them).
  The schedule toggle is an `SMAppService` login-item registration (`ScheduleToggle.swift`), so
  only the app can make it. A control channel into the app would be a new local surface that can
  lead to paid runs. It needs a security-impact statement and the owner's yes before it is built.
- **A GitPulse CLI belongs to GitPulse.** `vani mcp call gitpulse …` stands in for a native
  `gitpulse` read CLI, which GitPulse does not ship (the `gitpulse` binary reveals the app). File it
  there; when it exists, point the skill at it and drop the gitpulse entry here.
- **readOnlyHint is the server's word.** The bridge trusts two owner-installed binaries to label
  their own tools. A server update that marks a writer read-only would let it through. Re-check
  `vani --json mcp tools gitpulse` after a GitPulse upgrade.

## Job-site search launcher: LinkedIn, Glassdoor, Naukri (2026-11-17): what is left

The owner asked for browser-only scraping "with search terms" for LinkedIn, Naukri and Glassdoor,
"while not breaking their terms". All three forbid automated reading (extension/README.md). The
owner chose a launcher plus detection instead: the popup opens each site's own search in a tab and
reads nothing. Left:

- **Search URLs not tried live.** The formats come from third-party descriptions. Click each
  button once and check that the site shows the search.
- **LinkedIn and Indeed Scrape kept (owner's choice).** `scrapeLinkedIn` and `scrapeIndeed` in
  `extension/src/scraper.ts`, and Crawl all pages on those hosts, remain. LinkedIn §8.2 forbids
  browser plugins that scrape. The `jobsites.ts` `readsPages` flag is the one switch that would
  turn LinkedIn's reader off.
- **Glassdoor terms read only in excerpts.** Its terms page answered 403 to a fetch on 2026-11-17.
  The wording is from third-party copies. Naukri's page answered 403 too, and its clause was read
  from search excerpts.
- **naukrigulf.com is not covered.** Its terms are stricter (no extraction "whether automatic or
  manual"). It is neither detected nor refused.

## Job-board adapters: Himalayas and Remote OK (2026-11-17): what is left

The owner asked for adapters for "generalized job posting platforms like LinkedIn, Glassdoor and
more". They then chose public-API job boards over scraping. PLAN.md P19 and LEGAL.md keep LinkedIn,
Glassdoor and Indeed browser-only through the extension. Two adapters were built: `hm` (Himalayas
search API) and `ro` (Remote OK API). Left:

- **Remotive: not built, owner decision.** Its API docs invite use, at most 4 calls a day and 24 h
  delayed. Its robots.txt (2026-11-17) disallows `/api/*`, `/*category=` and `/*search=` for every
  agent, which covers the endpoint and both of its filters. `category=software-dev` listed 16 jobs.
- **The Muse, USAJobs, Adzuna: not built.** The Muse's API docs answered 403 to a fetch, so neither
  its endpoint nor its terms are verified. USAJobs needs an API key plus a contact email in a
  request header, and Adzuna needs an app id and key. A key is a secret and an email is personal
  data, so both need the owner's say.
- **Fetch frequency is bounded by the run schedule, not the adapter.** A daily run is what the data
  supports (Himalayas refreshes daily). Each extra `run-once` or `run-request` re-lists:
  - Himalayas costs at most 52 requests per term, at the per-host pace.
  - Remote OK costs one request.

  Neither publishes a daily cap for keyless use. A Himalayas key (60/min, 10,000/day) would need
  secret handling.
- **Himalayas' shared keyless allowance runs out.** The first live dry run (2026-11-17) answered 429
  with Retry-After 39 s, right after about 15 manual probes. The board was left unchanged to retry
  next run, as a throttled board should be. A second run minutes later listed 928 postings in 47
  pages ("machine learning engineer", country=US, seniority=Senior).
- **Duplicates of employer boards.** Since 2026-12-05 the near-duplicate stage folds a job board's
  copy of an employer's posting, digested ones included, with a place test that only needs the
  places not to conflict and never crosses a country (docs/RUNTIME.md "Near-duplicates"). On a copy
  of the live ledger taken 2026-12-05 (149,554 records) the first run folded 1,614 postings, all of
  them digested job-board ones: Dice 1,072 (966 onto an employer posting, 106 onto another job-board
  one), Himalayas 508, Remote OK 34; 859 of them by the widened place test. None waited for an
  undigested survivor. A second run wrote nothing. Since the job-board widenings (a related company
  name, a place written another way, full-text containment, a Himalayas cut title) the first run on
  that copy folds 2,799: Dice 2,117 (2,019 onto an employer posting, 98 onto another job-board one),
  Himalayas 644, Remote OK 38; 1,196 of them needed a widening (company 517, place 371, text 459,
  title 8, some several). A second run writes nothing. That count is a replay that reads no
  owner's-work store; the binary on a copy taken a few hours later (2026-12-06) folded 2,770 and
  kept 28 as the owner's work (26 that alone carry a re-triage reading, 2 marked or drafted), and
  one copy's survivor had closed in between. Residuals, not fixed (an in-memory replay,
  every count verified by it):
  - Of 7,970 digested Dice postings, 5,853 stay unfolded. 5,295 have no employer posting with the
    same role title and text (no twin watched, or a different title); 183 are only candidates (40 of
    an employer posting, 143 of a job board's); 250 are siblings of another job board's posting.
  - 26 copies stay because only the copy carries a re-triage reading (measured with the binary on
    a clone of the live state, 2026-12-06; 2 more are kept for a mark, label, resume or letter, and
    69 with a reading fold because their survivor has a reading or a mark). Carrying the copy's
    reading over to its survivor would release them.
  - A place's state is read even when a tag follows it ("Springfield, MO (HQ)"), so the same area
    in two states conflicts whichever way either side writes it. Against the rule before, on a
    clone of the live state (2026-12-06, old and new binary on identical copies) that folds 5 more
    copies (a state-only or city place inside an employer's list) and keeps 1 apart that folded:
    "New York, New York, USA" against "United States - NY New York", where the employer's text
    parses to no area and "New York" is now read as the state's name. Counting the city when the
    text names the state a second way (its code) would fold it again.
  - Raised in review of the change (PR #41) and left as they are, none seen on the live copy:
    - Work the owner records in the second between the stage reading the stores and appending its
      events is not seen by that run; the mark or note is kept, on a posting now folded.
    - A survivor's re-triage reading releases a copy's reading even when the survivor's text has
      changed since it was read; the copy's side is not checked for currency either.
    - The owner's-work probes (resume and letter directories) take no context: a stalled state
      volume holds the stage as it holds the ledger read before it.
    - Labels kept outside the state directory with `--labels` are not read.
    - The generic-name guard counts open employer names only, and a first-word relation reached
      through another, narrow key is not checked against the wide ones. Role, place and a text
      of 0.90 still have to pass.
    - The area-text fit takes a city written inside a longer city name of the same state
      ("Kansas City" in "North Kansas City, MO") for that city. An employer posting at the exact
      place is preferred when one is open.
    - A copy that fits an employer posting's place without conflict folds onto it even when an
      employer posting at its exact place is open but not yet digested.
    - A chain: a duplicate of a job-board posting that this stage then folds onto an employer
      posting. When the employer posting dies while the first copy is still listed and the middle
      one is not, the first copy stays hidden (`survivorGone` reads a Duplicate survivor as
      present). Related: a revived copy can be retargeted to an exact-identity twin that is not
      digested, and a text edit at that retarget too large to be kept across (`KeepAcrossEdit`) clears
      `duplicate_from`, so a copy whose replacement is later dropped does not come back.
    - Fixed: a Himalayas title cut inside an open bracket now scores employer postings on the better
      of its served title and its words before the bracket, so an identical 80-character employer
      title is still found as a candidate.
    - Two places with the same city and different remote scopes ("Remote - US", "Remote - Canada")
      have equal place keys.
    - Containment counts shingles, so a text that repeats one token passes on one shingle.
  - The board-excerpt guard (a board text of at least 0.4 of the employer's words before the
    board's window is looked up in the employer's text) keeps 4 copies apart that containment alone
    would fold: board texts of 101, 129, 130 and 340 words inside employer texts of 493, 685, 907
    and 909 (Himalayas 3, Dice 1). They may be excerpts of the same job; the guard is on purpose.
  - 63 are siblings of an employer posting at another place; the place oracle (state fit and area
    text) reads none of the remaining siblings as one place written two ways. 29 more match an
    employer posting of a related name, role and text at a place that conflicts.
  - 24 match an employer posting's role and text (0.90 or more, window or containment) under an
    unrelated company name, which is left apart on purpose: mostly staffing agencies listing an
    employer's role under their own name, the weakest evidence.
  - 9 match a digested employer posting of the same name, role, text and place and do not fold:
    1 is among the 4 excerpts above, and 8 the stage never compares. 7 are copies of one employer with 499 open
    postings: by a count of the stage's ordering (title overlap, then rank), 50 to 57 of its postings
    come before the twin, so the twin is past the 50-candidate cap (`candidates_capped`, 63 on the
    copy). 1 has the twin's role title, but its loose title words overlap the twin's by 0.60, under
    the 0.8 the candidate lookup needs.
  - Related names are found through a word or a 4-character prefix they share, so names that share
    only a generic first word ("The ...", "General ...") are all related, and many of them under one
    role would cost comparing. A word or prefix shared by more than 2 employer names no longer
    relates them, and a copy related to more than 2 names is compared with none
    (`NearDupRelatedMaxNames`, `related_skipped`: 9 copies on the live copy; the guard cost none
    of the 517 related-company folds). `BenchmarkNearDupStageGenericFirstWord` (every name "Company N") now
    takes 0.23 s, is not partial and folds 1,300. A copy whose employer is related to a third
    name through a shared word is not folded by the relation.
  - A Himalayas title cut at 80 characters folds onto a same-company employer posting (whose loose
    title overlaps by 0.8) or a related-company employer posting (indexed by its folded cut-title
    head, sharing `NearDupRelatedMaxNames` and `NearDupMaxCandidates`) whose title it is cut from;
    all 8 same-company copies on the copy fold, and related-company cut titles now fold under the
    same single-role and guard checks. A natural title of exactly 80
    characters whose employer twin Vani does not watch ("... Engineer I" when only "... Engineer
    II" is listed) still folds onto the longer title: no rule can tell the two apart.
  - The country rule keeps apart what it cannot place: of the 16 folds the earlier rule made that it
    now refuses, 7 are a region against a country inside it ("Europe" vs "Remote - Poland", "Asia" vs
    "Remote - India") and 3 a list with a place no table knows against a country it names; those may
    be the same job, left as siblings.
  - Employer re-posts that were both digested before either was compared are never folded (an
    employer's digested posting is not judged): 393 on an earlier copy, 69 of them one board watched
    under two tokens (such as `ab:shield` and `ab:shieldai`). These two counts come from a separate
    scan, not from the replay above, and were not re-measured.
  - Wrong-way folds (an employer posting made a Duplicate of a scraped job-board copy such as LinkedIn)
    are now prevented and repaired: `posting.SourceOf` shares the 17-domain aggregator registry in
    `internal/posting` with `jobsingest` and `unwatched` so all 17 aggregator domains rank in
    `tierJobBoard`, and `AnnotateNearDuplicates` runs an idempotent pre-index repair pass
    (`repairWrongWayFolds`, counted in `near_dup.wrong_way_repaired`) that reopens closed `Duplicate`
    employer postings pointing to open job-board survivors so they are indexed in the same run and
    outrank the job-board copy (preserving owner-work protections on digested copies and never
    reopening `Dead`/`Dropped` postings or chains onto closed/dead employer postings).
- **Source credit.** The posting URL is the job board's own page, which is the link back both sites
  require. The digest names the source only through that link and the board's `hm`/`ro` code;
  there is no "via Himalayas" text. Adding a source field to `posting.Posting` is a contract change.
- **freehire discovery.** `internal/discover/freehire` still reports `himalayas` jobs as "no Vani
  adapter reads this source" (its test pins that). A freehire suggestion of a Himalayas job cannot
  become a per-employer board, so that answer stays right until discovery learns to suggest the
  `hm` board.

## Profile discovery and the 15,000 cap (2026-11-11): what is left

`watchlist discover --profile` ([`SETUP.md`](SETUP.md) / `cmd/vani/discoverprofile.go`) and the shared posting
cap raised from 5,000 to 15,000 (`srcutil.MaxPostings`, `sources.MaxPostingsCeiling`).

- **First live run (read-only, 14 searches, no `--country`):** 1,084 distinct on-profile postings
  on 240 boards, 202 not watched (gh 59, ab 49, wd 28, sr 20, oc 12, lv 9, wk 7, bh 7, bz 5, tm 4,
  hb 1, rc 1). Before the evidence gate, the one-search tier was led by boards only the search word
  matched: "Agent" found a gym chain's front-desk roles and Securitas' guard roles, "Performance"
  found marketing roles. `--add` now stops before such weak boards: the second run, with the gate,
  found 142 new boards, 39 corroborated (gh 16, ab 8, wd 3, bz 3, oc 3, bh 2, tm, lv, rc, sr 1 each)
  and 103 weak, with the gym chain and Securitas weak and LG AI Research and Callosum
  corroborated. freehire's results moved between the two runs (1,084 then 1,000 distinct).
  The owner may also want to drop
  the generic words from `title_signals.include` or run with `--country US`; the config has no
  `exclude` location rule for discovery to apply.
- **Only Rust passes the skill floor.** The eligible pool is 17 entries (the career-pipeline note
  below), and only Rust is listed by 3 or more of them (Go is too short to search). A wider
  approved pool, or a lower `MinEntries`, widens the skill searches. A lower floor sends rarer stack
  names, which can be project names, to a third party; that is an owner decision.
- **On-profile results Vani cannot add a board for, by source (684 of 1,084):** adzuna 53,
  eightfold 53, whatjobs-es 47, naukri 28, whatjobs-my 22, comeet 20, eures 20, shine 19,
  whatjobs-uk 19, manatal 16, oracle 16 ("the posting URL names no board"), digitalrecruiters 15,
  successfactors 13, icims 6. Most are aggregators. **Eightfold** has an adapter (`ef`) but no
  `sourceATS` row: its board is the company domain plus the careers host, which the result URL
  does not name reliably. The mapping needs live result URLs read first. **Oracle**: freehire's
  URLs for 16 results name no `oc` board that `sources.BoardFromURL` reads.
- **Not raised with the cap:** the Workday and Oracle HCM defaults (`workday.MaxPostings`,
  `oraclehcm.MaxPostings`, still 5,000; a board may set `max_postings` up to 15,000),
  `advance_per_run` (at most 5,000), `semantic warm --max` (5,000), `jobs export --top` (5,000), and
  the extension's `DAEMON_WORKDAY_MAX` (mirrors `workday.MaxPostings`).
- **A Workday board at the 15,000 ceiling** lists in about 1,600 requests, some 27 minutes at the
  per-host pace (`TestCapFor`). No board sets that today; the largest live board is 2,913.
- **Mirror boards are judged on freehire's sample only** (`freehire.MinMirrorShared`, 2026-11-11).
  A board folds into another when every on-profile posting freehire returned for it, by title and
  location, is on the other; a posting cut off one board's page by the 100-result limit can keep
  two copies apart, and two employers that each list the same two titles in one place would be
  folded wrongly (shown, with the mirror's own add command, not hidden). The watchlist itself is
  not checked: boards added before this (the owner's `oc jpmc/jobsearch` and `jpmc/CX_2001`,
  `gh stone` and `jornadatecnologiaengenharia`) are still read separately each run.

## Autofill rework (2026-10-28): what is left

Stale answers, write-verify, undo, drafting, the on-device decider, and fact and choice answers
from the knowledge base (extension README "Use", "How a second form gets faster", "Live help";
RUNTIME suggest/draft; macos/README "On-device decisions"). The first round's gaps were closed in
the second: the id/wording conflict is settled by the on-device "same question?" op; a past date
or an option the form lacks says why in the panel (`whyNoMatch`); a handle is not a URL; the
local-to-app migration merges a copy at most once (`vaniBankMerged`); masked inputs, focus and
hidden tabs in write-verify; a run-wide time budget for the on-device model; the outcome log is
locked across processes; an older `vani` gets the old request shape; `bundle.sh` was run into a
scratch folder and the bundle verified. What remains, by design or unmeasured:

- **A reworded id read as `likely` fills green.** When the field's id and its exact wording name two
  answers and the Tessl embedding reads the two wordings as `likely` (cos >= 0.95, no lexical veto),
  the id's newer answer fills confidently, the one path where a cosine makes a fill green. On the
  owner's bank (205 answers, 234 wordings, 2026-12-03) 32 pairs of wordings from different answers
  were `likely`, and some of them looked like different questions; the tier's 0 false merges are on
  the 106-pair fixture, not held out. If one bites, make this path yellow too. Only the first Fill
  round runs the meaning phase; a field that appears in a later round gets the plain yellow fill
  (dropdown picks while a list is open run in every round).
- **By-meaning yellow fills: cutoffs not held out.** New questions (`likely`, one owner) and option
  picks (best >= 0.85 and a 0.05 lead) were read off the cases they were tested on. Option picks, on
  the 28 of extension/test/vectors/option-picks.json's 37 synthetic cases a gated field can reach:
  words alone 8 right, the embedding 8 more, 0 wrong, 12 left alone. The Go test
  `TestRealOptionPicksFixtureIsTheModels` (`-tags tessl`) keeps the recorded cosines the model's; like
  every real-model test it looks for the snapshot in the Hugging Face cache only, so since the snapshot
  moved to Application Support it SKIPS unless `VANI_TESSL_SNAPSHOT` names it (`VANI_EMBED_REQUIRE=1`
  turns the skip into a failure).
  No "different" verdict: where the Apple model said two wordings differed (exact wording's answer,
  green), the embedding leaves the yellow fill.
- **Word-overlap option picks still demote their answer.** A yellow fill saved unchanged marks its
  answer for review (bank.mergeCapture). Fills yellow only for an embedding's reading
  (`filledBy.meaning`) are exempt; the older word-overlap inferences (`mapChoiceFor` "inferred", a
  self-identification sentence) are the same shape and still demote. Owner's call.
- **Safari's `similar`** goes through the agent over XPC; it has unit and in-process XPC tests
  but was not run in Safari itself. Neither was its cost beside the daemon's idle embedding warm on
  the GPU measured.
- **An edited draft or chosen option is still saved for review** (yellow next time), as drafts
  always were: the edit does not make it confident.
- **Migration crash window.** A crash after the app took the merge and before the digest was
  written merges the same copy once more on restart; the app's newer rows win, nothing is lost.
- **A hidden tab** pays one extra settle per Fill (the browser can stretch it to about 1 s).
- **The retry as typing** (only after a page threw a written value away) focuses that field for the
  moment of the write, so the field you were in sees a blur; focus is given back to it.
- **An older `vani` and a page of only choice questions**: nothing to send in the old shape, so
  Suggest says Vani is older than the extension.
- **Fact and choice answers** come from one Claude turn per page (at most 15 fields), each grounded
  and cited; a question the knowledge base does not answer is left with that reason. The success
  rate is now in `state/suggest/outcomes.jsonl` (`answer_asked`, `answer_answered`) and has not been
  read yet: no live run was made.

## Source wave 2 (2026-10-28): what is left

- **Owner decisions:**
  - SmartRecruiters' robots.txt disallows every agent but LinkedInBot. The adapter reads its
    documented public API anyway, and it is live on ServiceNow and Canva. No new `sr` boards were
    added in wave 2.
  - `joburl.IDParams` is matched case-sensitively on both sides (Go and `extension/src/applied.ts`).
    `extension/test/vectors/joburl.json` pins `GH_JID=1` as dropped, so IBM's `jobId` is not
    kept. Changing that means changing the shared vector.
- **Bounded detail step:** `srcutil.PlanDetails` now plans Workday, SmartRecruiters, Oracle HCM,
  Rippling, Avature, TalentBrew, Eightfold and Apple. Eightfold joined on 2026-11-11: stored
  postings are reused and re-read on their turn (its search rows carry no updated stamp), new
  rows are prefiltered by title. Both Eightfold and Apple now list up to 500 positions
  (`eightfold.MaxPostings`, `apple.MaxListed`) with at most 100 detail requests a board a run
  (`MaxDetails`): new positions first, the rest deferred (`Stats.Deferred`, in the run record;
  not returned or stored, so their absence ages nothing). Without the stored postings the old
  bounds stand (Apple 200; Eightfold fails a board over `MaxDetails`). Microsoft's host had
  answered 429 in 9 of 12 runs while every run re-read all ~137 details; that reuse ends the
  429s is inferred, not yet seen live. That a board of more than 200 positions is served at
  deep offsets is also unseen live: the paging is tested against fakes only. Not yet on it:
  - IBM, D. E. Shaw and Atlassian (one-request lists).
- **Duplicate `maxGone`:** `apple`'s `maxGone` copy is the one left (Avature's and Eightfold's now
  use the shared form); `srcutil.MaxGone` is the shared form.
- **Robots reads:** `talentbrew` and `avature.checkRobots` each read robots.txt twice per board.
  `page.RobotsAllowsPaths` answers several paths from one read.
- **Eightfold:** robots.txt is now read before the first pcsx request, so a robots.txt outage
  fails Microsoft's, Qualcomm's and Netflix's boards. Before, pcsx boards never read it.
- **TikTok:** the unfiltered board (4,318 rows on 2026-10-28) was near `srcutil.MaxPostings`
  when it was 5,000; it is 15,000 since 2026-11-11. `max_postings` applies to `wd` and `oc` only. The live board uses searches and a
  country filter.
- **Bloomberg (av):** its "Salary Range = 110,000 - 190,000 USD Annual" line does not match
  `basePayRE`, so no pay line is read.
- **TalentBrew:** `baseSalary` was an empty template on all 25 pages sampled, so the pay path is
  tested against schema.org's shape only.
- **Workday:** a stub listing row (no path or title; Mastercard and HPE, 2026-10-28) is left out up
  to the listing's shortfall. A stored posting whose row becomes a stub ages out like any absent
  one.

## Career pipeline on rkb (2026-10-24): what is left

Resumes, answer drafts, the semantic profile and DevPrism now take only `kbsync.Eligible` bullets
(docs/RUNTIME.md, "The knowledge base" and "Building a resume"). Installed 2026-10-24; the
`kb sync --replace` ran (backup `state/kbsync/backups/career-20261024-143402.db`, 43 blocks; DevPrism
now holds 19).

- **The approved pool is small: 17 entries, 37 bullets** (of 82 entries, 382 bullets), and 31 of
  them are the base resume's. About 70 listed bullets fail only because they have no round-2 reader
  pass on their current wording (rkb's two-round gate, lint.go:449-476). Running rkb's round-2
  readers on the CV and tailored selections widens the tailoring choice and DevPrism's ranking
  evidence. An owner decision, not code: keep two rounds everywhere, or relax drafts and ranking to
  one reviewed pass while resumes keep two.
- **Forced rescore.** `vani rescore` scores only postings with no rank, so the ~6,000 postings
  ranked before the replace keep coverage from the old DevPrism blocks. A `--all` (bounded, DevPrism
  only) would re-rank them.
- **rkb fit under load.** At a load average of 119 (other sessions compiling) rkb's Chrome fit
  outlived its 100 s and `vani resume` failed with `timeout`. A load-aware or longer fit bound needs
  the 360 s total re-budgeted.
- **The family rule has not run live.** Built after the last successful live run (v3, which showed
  two framings of the tessl work); the run after it timed out under load.
- **Pre-existing:** `TestDailyRunRereadsTheWatchlist` and `TestRunOnceOverridesReachTheAppAndTheRecord`
  fail on clean `e9710ea` too, and a `cmd/vani` test run leaves `cmd/vani/runs/inbox.json` behind
  (also on clean HEAD).
- **rkb is not under version control** (`career/skills/resume-knowledge-base`); Vani mirrors its
  review hash and selection defaults (eligible.go) and holds them to it with the real-bank oracle.
- **Docs merge:** README.md, docs/RUNTIME.md and this file are also edited in `tmp/wt-jibe`
  (`sources-live-audit`).

## Remaining after the final landing (2026-10-20)

The ranking and filtering audit and its status per finding are in
[RANKING_PLAN.md](RANKING_PLAN.md). What is done there is not repeated here; this is what is left.

- **The semantic floor before Liquid D** (Phase 3). Pick it from the live distribution once the
  owner has seen it. Without a local model, a posting under the floor would wait for the paid
  call, so the floor only defers.
- **Semantic calibration, `internal/semantic` Version 4 → 5 (2026-10-24).** The ceiling anchor now
  averages its best third of sentences (`anchorDepth`: `round(n*8/24)`, at least 1: 2 of the owner's
  6) instead of all of them, the same top-third statistic a posting's raw score is (best 8 of the
  24-chunk cap). Measured with the real model on the owner's live profile (variant V5, 34 saved, 12
  hidden, 300 random new postings): ceiling 0.758 → 0.807, saved jobs at 0.95 or more 82% → 8.8%, 85%
  of saved inside (0.6, 0.95), saved median 0.823 against 0.601 for the population; the order of
  postings and the ranking AUC (saved over population 0.849) are unchanged, since only the scale
  moved. Floor, knee 0.8 and tanh are unchanged; the off-domain anchors are read in full as before.
  `ChunkVersion` stays 3, so the bump rescores from the vector log and embeds no posting. Still
  open: the floor (0.655 here; pooling or a top-third floor were measured and rejected or deferred
  as a separate decision) and that the saved set is 34 jobs (bootstrap 90% interval for the share
  inside (0.6, 0.95): 74% to 94%). `tmp/kbaudit/calib/` holds the harness and `full3.out`.
- **Calibration (≥100 judged labels) and the weight fit (≥150).** Nothing to build until the weekly
  `vani audit` has produced them (about 150 a month at the planned cadence). Both must refuse below
  their threshold with a "could not run" result, never a quiet fit.
- **Owner config, not code:** a location `exclude` (RANKING_PLAN F3), `advance_per_run` 750 (the
  default stays 300), the cloud shadow ([`RUNTIME.md#cloud-shadow`](RUNTIME.md#cloud-shadow)), and the Engineering Manager
  question (TRACKS.md).
- **DevPrism upstream:** report `coveragePercentage: null` for a JD with no must-have skills
  (`jd.rs:559`, `gap.rs:246` under `/Users/bharath/Code/devtools/DevPrism`). Vani already reads
  both the old `0` and the new `null` as "no must-haves" and nothing else as a measurement
  (`internal/resume/tools.go`), so this is not blocking.
- **Jobs-tab impressions carry no scores.** `vani impressions log` takes keys and positions, so a
  fitter that wants a Jobs row's Score parts joins the key to the ledger at read time. Digest rows
  carry their parts as shown. A failed report is shown on the Jobs tab and the Audit tab
  (`impressionsError`); it still carries no scores.
- **The Mac app's UI-automation tests are skipped without accessibility trust** (the test runner
  must be trusted); `swift test` reports them as skipped, not passed. Run them once on a trusted
  session before a release that touches the Jobs tab.
- **The extension keeps a second scorer for postings Vani has not read** (`extension/src/relevance.ts`,
  a heuristic with a generic profile). It shows Vani's own row when the posting is in the ledger and
  a pill labelled "Estimate" otherwise (extension README); the two can differ. Retiring the estimate
  means asking Vani to score a page it has not ingested, which is a contract change.
- **`internal/decide/kbmatch/jev.go`** holds the option descriptions and could be renamed
  `descriptions.go` the next time that package is touched.

## Needs the owner's go-ahead

- **Converge egress with Manvi.** [`internal/egress`](../internal/egress) re-implements manvi/fetch's rules because
  manvi/fetch is GET-only, reduces bodies to prose and caps them for model context, so it cannot
  carry ATS JSON or Workday POSTs. Fix: Manvi exports its vetting + pinned dialer as a reusable
  policy; Vani wraps it and deletes its copy. A Manvi change plus a Jarvis pin bump.
- **LLM traffic bypasses Vani's egress.** Manvi's Gemini/Anthropic adapters open their own
  connections to their fixed vendor endpoints. The model cannot choose the destination, so this
  is not an SSRF path, but it is a second outbound path. Resolved by the same Manvi egress export.
- **n8n-email-engine `vani.event` lines** feeding the ledger (alerts from email). A change in
  another repo.
- **DevCouncil's `devcouncil/lappi` onto `decide/lappi`.** The client and request code now live in
  this repo's nested module, `decide/lappi` (moved, made generic: `NewRequest`, no defect-class
  constants); DevCouncil still has its own copy, so there are two until this lands;
  `decide/lappi/drift_test.go` fails if their code (comments aside, imports included) diverges. It
  compares against `.deps/DevCouncil` (bootstrap's pinned clone, which CI uses) or the owner's
  `devtools/DevCouncil`, and skips with a message only when neither exists. Both copies of
  `client.go` read replies with `encoding/json/v2` since 2026-11-16 (DevCouncil `637b754a`, the
  commit `scripts/deps.lock` pins). The change: DevCouncil
  requires `github.com/bharathvbcr/decide` and keeps only its defect-class request, `asker.go`,
  `record.go` and `diffsplit.go`. Blast radius: replace directives in a dependency are ignored, so
  every module that builds DevCouncil through a `replace` (Manvi, Jarvis, Vani's workspace) needs
  its own `require` + `replace` for `decide`, or `decide` must be published. That touches Manvi's
  `go.mod` and `module-pins.txt` and Jarvis's `go.mod` and `upstream.lock.json`.
- **n8n-email-engine onto `decide/jev`.** The email engine's inline Jev client has no context, no
  cancellation and no spend cap. Moving it needs two additions to `decide/jev`: a configurable
  endpoint (with the email engine's key-host and loopback-http rules) and a caller-shaped `state`
  (it sends `{from, subject, snippet, bulk_mail}`, not `{"text": ...}`).
- **Lappi training (approved, deferred).** Lappi-decision's decision pool carries one choice slot
  per example, so the triage question is split for Lappi into four single-slot families
  (`career.jd_role_fit`, `career.jd_sponsorship`, `career.jd_work_mode`, `career.jd_seniority`;
  fixture v2). Vani's Lappi backend routes each slot to its family; the Liquid decision model
  (over OpenRouter) and the LLM still get all four slots in one request. The generators are being written in Lappi-decision; the training run
  waits for the owner.
- **Title drops count toward `advance_per_run`.** A title drop asks no backend, so leaving it out
  of the cap would let a run triage more postings for the same spend. The owner kept it counted
  when approving `title_signals.read` (2026-10-19). Changing that needs their go-ahead.

## Audit 2026-10-19: criteria not built as written

Each was decided on evidence; the cards' other criteria were built and tested.

- **Card 13: marks writes still read the store first.** The criterion asked `marks.write` to
  append without re-reading earlier lines. The read is what refuses to append to a corrupt store,
  and it folds the entry a write returns, so it stays. Its cost is bounded instead: a write
  compacts the store once it passes 1 MiB with more than half its lines superseded, or when its
  line would pass the 8 MiB cap (`internal/marks`). Interleaved A/B, min of 5, per mark: 1 MiB of
  history 16.6 -> 12.3 ms, 4 MiB 46.2 -> 12.4 ms, 7 MiB 77.9 -> 12.9 ms. If the live marks alone
  grow past a few MiB, the next step is a faster line decoder, not dropping the check.
- **Card 12: only the reasoning headroom is clamped.** `llmbackend.Shape` keeps the headroom from
  lifting `MaxTokens` past the model's output ceiling. A request already over the ceiling is not
  lowered: Manvi refuses it before sending, which is louder than a silently smaller budget.
- **Card 12: no untrusted-content frame to move the reasons facts across.** The
  `career.jd_reasons` question goes only to the Liquid decision model through the OpenRouter
  client `decide/jev` (`cmd/vani/reasonscmd.go`), whose state carries no
  BEGIN/END UNTRUSTED markers. The context is now capped at `jdtriage.MaxContextBytes` with the
  facts kept; only the coverage percentage is the pipeline's own fact, and the missing
  requirement names are posting text and are labelled so.
- **Card 12: no shadow over-count found.** Unsampled questions write no shadow keys, and the live
  ledger had 2,176 records with shadow keys, none left over from an earlier triage. The one path
  that could leave one (a dead posting with no `died_from` coming back live) is closed: a triage
  now replaces every earlier `triage.*` key.
- **Card 11: the Mac app's models were not moved into `VaniApplyKit`.** They are already testable
  through `@testable import VaniApply` (`VaniApplyUITests`), and moving `AppModel` would link
  SafariServices and ServiceManagement into the Safari appex and the native host. `JobsModel`
  gained unit tests that need no accessibility trust; `AppModel` has none, since its init reaches
  the App Group container, SMAppService and a timer. Splitting those behind injected seams is the
  route to testing it.
- **Card 6: eval labels do not follow a re-keyed posting.** `vani migrate rekey-fallback` moves
  ledger events and marks. Labels (`labels.jsonl`, keyed by posting) can live in the repository's
  `eval/jd_triage` rather than the state directory, so the migration cannot find them all. No
  fallback-keyed posting exists today, so none is labelled; if one ever is, re-point its label by
  the old -> new map in `ledger/rekey-fallback-title.json`.
- **`TestJobsInsightScalesTo5000Postings` has a tight bound under load.** It ran 5.7-6.5 s under
  `-race` on a quiet machine and passed its 10 s bound, but crossed it twice while a Swift build
  ran alongside. Not a code fault; raise the bound or skip it under `-race` if it recurs.
  (Superseded 2026-10-21: ft-2673557b made the test count allocations, 4.00x for 4x postings,
  instead of wall time, `cmd/vani/jobsscale_test.go`.)

## Audit 2026-10-20: decisions and deviations the audit found unrecorded (recorded 2026-10-21)

Each is a decision or a deviation from a card's criterion that lived only in a card log or a code
comment, so the next audit would report it as a bug. Line numbers are on main at `2fcac90`, except where an entry below was re-checked on `0c27a13` (2026-10-21).
"Fable delegated" is the owner's delegation to the Fable advisor on 2026-10-21.

- **A4-3, page half: page boards fail on http links off the default port, by design (2026-10-20,
  ft-e97abbbf criterion 3, amended).** `upgradeHTTP` (`internal/sources/page/page.go:446-457`)
  rewrites an http link on port 80 or no port to https and leaves any other port alone; a posting
  the operator's pattern selects but that is not https then fails the board in `fetchableURL`
  (`page.go:414-418`, `:334`) instead of being fetched somewhere else or skipped (a skip would mark
  it dead). Pinned by `internal/sources/page/page_test.go:305-309`. The https form of another port
  is a guess.
- **ft-bcf3eb75 criterion 4: kbsync saves every 16 blocks and once at the end (2026-10-20; amended
  and DECIDED 2026-10-21, Fable delegated, decision 2).** At most `ceil(n/16)+1` writes per pass,
  not one per block: `flushEvery = 16` (`internal/kbsync/state.go:96-99`), the batch flush at
  `internal/kbsync/apply.go:150-151` and the final flush on every return (`apply.go:79`, which does
  nothing when nothing is unsaved, so an exact multiple of 16 saves `n/16` times). A crash between
  saves loses at most 15 records, whose blocks are sent again unchanged (state never runs ahead of
  DevPrism). `internal/kbsync/batch_test.go:48` pins 3 saves for 40 blocks.
- **ft-1045267a D17: the llama-server device is fixed to Metal, not configurable (Fable D17;
  decided before the 2026-10-20 audit, date not recorded; first written here 2026-10-21).** `internal/localserver/localserver.go:71-81`
  passes `--device MTL0 -ngl all` always. The owner's rule of 2026-10-18 is that the served path is
  Metal and CPU is never a fallback; a configurable device was declined on that ground. Without
  MTL0 llama.cpp exits at once ("invalid device") and the run goes on without the shadow, rather than
  measuring a different numeric path.
- **ft-1045267a D18: the native host does not check the extension id (Fable D18; decided before
  the 2026-10-20 audit, date not recorded; first written here 2026-10-21).** `macos/Sources/vani-apply-host/main.swift:20-29` requires only a
  `chrome-extension://` prefix. The boundary is Chrome's `allowed_origins` in the manifest that
  `ChromeConnector` writes; the argument comes from whoever launched the process, so an exact-id
  match in the host would add no protection (a same-user process can pass any id), and the id the
  user chose is in the app's defaults, which the host cannot read.
- **B2-6: the native host is a same-user deputy; a parent-process code-signature check and
  `#if DEBUG` gating of `--store-dir`, `--vani`, `--anthropic-account` and `--no-keychain` are
  DECLINED (audit 2026-10-20; decided 2026-10-21, Fable delegated).** The host runs as the user
  (`main.swift:20-29`) and the flags (`main.swift:31-58`) grant nothing a same-user process does
  not already have. Security impact: no change. Revisit if the host gains a capability the same
  user cannot exercise directly, for example a Keychain ACL bound to the host's signature.
- **R1 "seen recently" half of reopen: BLOCKED on a contract change (2026-11-12, the owner decides).**
  A policy or title reopen could apply at once for a drop its board's latest full listing (within
  36h) still showed, and wait for a sighting otherwise. No existing annotation tells which: a dropped
  record is closed, so the absence pass never ages it (`missed_runs`, `missed_since` and
  `mass_missed_since` stay as they were at the drop), and a full listing that shows it again, same
  text, writes no event (`default: s.Unchanged++` in `reconcile`; an event would move its last event,
  which dates the drop the digest footer counts). Its last event is the drop itself, so it says only
  that the posting was listed before the drop. What it needs is a per-key "last full-listing sighting
  time" that does not move the record's last event: a ledger field or annotation excluded from
  `LastEvent` (a change to the `internal/ledger` contract), or a state file beside
  `reopen/pending.json` holding, per board, the time of its latest full listing and the dropped keys
  it showed. Not built.
- **A2-4 residual: CLOSED 2026-11-12.** A board under `liveness.mass_min_open` (10) whose
  non-empty listing leaves more than half of its open postings absent (and at least 2) is a mass
  absence and holds them 14 days (`massAbsence`, docs/RUNTIME.md "Mass absence"; oracle and
  property test updated from the rule text). The record below is kept for history.
- **A2-4 (history): a well-formed empty listing during an ATS outage ages the board; no floor
  (audit 2026-10-20; DECLINED 2026-10-21, Fable delegated).** The reasons and the contract are in
  "Known limits" under "Absence ages every open posting" (the Residual bullet). **Revisited
  2026-11-12, not closed:** a board with `liveness.mass_min_open` (10) or more open postings, or
  any board from 2 open that answers empty, now holds its postings 14 days (docs/RUNTIME.md "When a
  posting dies"; `ReconcileShort` for a short listing). The residual is a board under that floor
  (5 postings, say) that answers a well-formed non-empty list missing most of them: it still dies
  after two such reads, and `died_from` restores the postings when the board lists them again.
- **ft-3189102e criterion 2: `COUNTRY_SECOND_LEVELS` is 14 second levels, so `a.me.uk` and `b.me.uk`
  collide (2026-10-20).** `extension/src/normalize.ts:124-141` (`ac co com edu go gob gov ltd mil ne
  net or org plc`); `siteKey` keeps the last two labels for any other suffix, so `me.uk` is one key
  for every `x.me.uk` (and `ltd.uk` is covered, `me.uk` is not). It is not a full public-suffix
  list. Per-tenant ATS subdomains collapse by design: `acme.greenhouse.io` and `boards.greenhouse.io`
  are the key `greenhouse.io` (the comment's own example), so a field signature is per ATS, not per
  tenant. A public-suffix list would be a new dependency and needs the owner's go-ahead.
- **A2-7: `rekey` refuses on Windows (decision 9; 2026-10-21, Opus build session).** A platform
  limit, not a defect: `rekey.Run` returns `ErrUnsupported` on `GOOS=windows` before writing
  anything (`internal/rekey/rekey.go:101-102`, `:118-121`), because the ledger stays open (locked)
  while its events file is replaced and Windows cannot rename over an open file.

### Built-session additions (2026-10-21, Opus build session; owner or Fable delegated where named)

- **ft-3d83fba9 criterion 2 was BUILT, not declined; the size measured was synthetic.** The
  decision-3 rule (build if `BenchmarkLoad` is at least 100 ms) fired: G15 measured 0.832 s
  interleaved min (1.222 s block min, n = 5) on a synthetic 200k-employer x 3 FY index, because no
  production LCA index exists in the live state (`internal/lca/load_bench_test.go:34`). Result:
  `LoadView` 19 ms against 947 ms for a fresh-process `Load`, 57 allocs against 4.80M
  (`internal/lca/view.go:288`, `view_bench_test.go:21`). There is therefore no decline to record.
- **ft-3d83fba9 criterion 5: `srcutil.GetJSON` streaming DECLINED (decision 3; 2026-10-21, Fable
  delegated).** Measured (G15 `BenchmarkGetJSON20MiB`, synthetic 20 MiB body, fake `Doer`,
  `MaxBody` 64 MiB, interleaved min): 76.8 MB/op, 22.1k allocs/op, 26.3 ms.
  The gain would be memory only; bodies are capped at 64 MiB (`internal/sources/srcutil/srcutil.go:31`);
  boards run serially; `json.Unmarshal` already rejects trailing data (`srcutil.go:169`); the body is
  read once with `io.ReadAll(io.LimitReader(...))` (`srcutil.go:243`). Reopen trigger: a board body
  at or above 32 MiB (half the cap).
- **ft-3d83fba9 criterion 4: `ledger.Record` contract delta (Fable, delegated; 2026-10-21).**
  `Record.BodyEvicted` (`json:"-"`, `internal/ledger/types.go:26-47`) is true when a Dead, Dropped or
  Duplicate record's `Description` was dropped from memory. `File.All()` returns those records with
  an empty `Description` and reads nothing from disk (`internal/ledger/file.go:576-583`); a caller
  that needs the text uses `ledger.Full` (`internal/ledger/evict.go:171-174`), `File.Get`
  (`file.go:560`) or `File.Hydrate` (`evict.go:149`), which fail with `ErrBodyUnavailable`
  (`evict.go:50`) rather than return another body. Heap after `Open` of a 20k-record, 80%-dead
  synthetic ledger fell from 100.7 MB to 34.3 MB (34%); `Open` ns/op rose 9.1% (148 to 162 ms, min of
  5, loaded), accepted by Fable (once per process, 66 MB saved). The one consumer that needed text,
  `warmSemantic`, hydrates only owner-marked closed records (`cmd/vani/semanticwire.go:188-193`,
  `cmd/vani/app.go:310`); the `vani semantic warm` CLI does not yet (ft-0aa92138). The single-row
  `jobs` commands no longer read every body: see the next entry (`ReadSnapshotScoped`, on main).
- **ft-2673557b `jobs find` / `jobs mark` under 250 ms: criterion 2 met in the cleaner measurement,
  not re-verified on a quiet machine (2026-10-21; supersedes the first, partial entry).** Two merges.
  First (75732b2): `newRowInsight` learns boilerplate only from the row's own company
  (`cmd/vani/jobsinsight.go:284`); the regression was commit 3255839 putting the full-ledger learn
  on every `find`. At load 28-33, `mark` 2193 to 244 ms and `find` 2094 to 255 ms; allocations 14.13M
  to 524k and 14.28M to 670k. The rest was `ledger.ReadSnapshot` I/O. Second (0c27a13, commits
  1f306aa, a810bd4, aefe615): `ledger.ReadSnapshotScoped` (`internal/ledger/lean.go:250`) cuts the
  description out of each line before decoding for every record outside the row's company, then
  hydrates the row's company by offset with a byte compare (a mismatch is `ErrBodyUnavailable`,
  `lean.go:217-225`). `jobs show/mark/note/find` read through it (`rowScope`, `rowRecord`,
  `cmd/vani/jobscmd.go:430,447`; `jobsStateFor` at `:458`; callers `jobscmd.go:300,380`,
  `jobsfind.go:84`), and a record whose body was skipped is refused, never emitted. Fail-closed cut
  (`stripDescription`, `lean.go:57`): only compact lines with exactly one posting and one
  `description` key, no escaped or non-ASCII keys; the description's escapes are validated so
  `ReadSnapshot` and `ReadSnapshotScoped` agree on a corrupt line; a canonical line never falls
  back to the full decode. Rows are byte-identical to the full-read path
  (`TestScopedReadRowsAreByteIdenticalToTheFullPath`). Fuzz: 10.7M + 4.0M execs, then 2.1M + 1.3M
  after the fix, 0 crashers. **Numbers, synthetic 10k postings of about 6 KiB, interleaved min of 5,
  Apple M5 Pro, measured on a loaded machine (load average about 17-20):** `mark` 136 to 90 ms,
  `find` 130 to 94 ms; B/op 111 to 55 MB (`mark`), 119 to 62 MB (`find`); allocations unchanged.
  After the fail-closed fix, at load 80-89: `mark` 205 ms, `find` 283 ms, which is not comparable
  (the machine was saturated). So both are under 250 ms only in the cleaner run; wall-clock was never
  taken on a quiet machine, and no rerun is recorded. State the criterion as met under load, not as
  a quiet-machine figure.
- **ft-b6b00b08 A2-3: marks line cap raised 8 to 16 KiB; a downgrade limit (Fable decision; 2026-10-21).**
  `maxLineBytes = 16 << 10` (`internal/marks/marks.go:77`; the downgrade warning is at `:74-76`).
  `marks.jsonl` written at or after this change may hold lines up to 16 KiB; an older binary with
  the 8 KiB cap returns `ErrCorrupt` on such a line, so do not run an older `vani` against a store a
  newer one has written escape-heavy notes into. Not a migration: no bytes are rewritten.
- **ft-22d7da5f: atomic writes and symlinks (Opus design decision, accepted 2026-10-21; merged
  2fcac90).** Directory components resolve, so a state directory that is itself a symlink works
  (iCloud, an external disk). A program-named leaf is never written through a symlink:
  `atomicfile.Write` replaces the link with a regular file, as before
  (`internal/atomicfile/atomicfile.go:28-37`), `OpenAppend` refuses a linked leaf with
  `ErrLinkedLeaf` and creates or removes nothing (`atomicfile.go:85-116`, error at `:18`), and a
  directory, FIFO, socket or device leaf is `ErrNotRegular` (`internal/atomicfile/resolve.go:10-36`).
  Only the operator-chosen config path follows its link, resolved once and used for both the lock and
  the write. Security impact: no widening against the pre-change code; a planted link in a state
  directory still cannot move a write outside it (the first version of this fix could, through the
  eval text cache and the logo cache; tests assert outside files stay untouched). Consequence: an
  append-only file (ledger, marks) that is itself a symlink now fails loud instead of starting an
  empty history; replace it with the file, or link its directory.
  The refusal is wired at both append owners: `ledger.Open` opens its events log with
  `atomicfile.OpenAppend` (`internal/ledger/file.go:100`) and `marks` its store
  (`internal/marks/marks.go:447`), so a linked leaf returns `ErrLinkedLeaf` wrapped, with no empty log
  created and no history replaced. Pinned by `internal/ledger/symlink_test.go:30,40`,
  `internal/marks/symlink_test.go:29` and `internal/atomicfile/symlink_test.go:47,69` (a dangling link
  too).
- **ft-60d1dc8e: TypeScript 7.0.2 is not "no transitive packages" (accepted by Fable; 2026-10-21).**
  The exact pin (`extension/package.json:8`) is the native compiler: `typescript` plus 20 optional
  `@typescript/typescript-<platform>` packages, 21 entries with sha512 hashes in `extension/bun.lock`
  (`typescript` at line 52). Opus verified that all 21 share one maintainer set. The typecheck gate
  requires `tsc --version` to equal `Version <pin>` and never reports ok without running tsc
  (`extension/scripts/typecheck.sh:26-29`).
- **ft-c567ded5: rankfit floors (Fable kept the constants, decision 4; 2026-10-21).**
  `MinHeldOutPairs` 200 and `MinScoredStratumPairs` 50 (`internal/rankfit/gain.go:15,21`), which needs
  at least 13 scored held-out items, about 200-250 labels, so the first fit at 150 is often refused
  by design (fail closed); `HeldOutAllowedSkips` 3 of a 30-item split, so 27 (`internal/eval/heldout.go:43`);
  `MinInclusionProbability` 1e-9 (`internal/eval/store.go:76`; below about 1e-154 the weights overflowed
  to NaN). The reasoning is in `docs/RANKING_PLAN.md` ("Rank learning", the `Beats()` rules, lines
  203-219); not repeated here.
- **ft-a1bb3507: the fieldtriage guard is a first line, not a proof (Opus decision; 2026-10-21).**
  Known misses: a digit or punctuation inserted inside a word ("c1tizen", "c.i.t.i.z.e.n") and a word
  written wholly in a non-Latin lookalike script. Fail-safe false pins, kept on purpose (they become
  a manual answer, never a draft): "military-grade", "Asian market", and any label containing
  "criminal". The backstop is after the model: `suggest.Run` drafts only an `essay` reading of a label
  `fieldtriage.Sensitive` does not flag (`internal/suggest/suggest.go:158`,
  `internal/decide/fieldtriage/fieldtriage.go:135-146`), and a word mixing Latin with another
  alphabet is pinned `self_identification` (`fieldtriage.go:153-157`, `fold.go:171`). Not a personal-data
  leak: only the job site's label text leaves.
- **ft-a1bb3507 follow-up: the fieldtriage guard speedup is on main, not pending (939ec8e, merge
  68dba78; 2026-10-21).** `folds` returns the four readings (invisible character as nothing or as a
  space, tag joining or separating) once each: identical readings are dropped, so a plain label is
  scanned by every pattern once, not four times (`internal/decide/fieldtriage/fold.go:36-59`).
  `Sensitive` folds once and shares the result with `guardForms`
  (`fieldtriage.go:135-146`, `:150-152`). The commit message's figures: `Guard` on 64 KB 224 to 50
  ms, under `-race` 6.1 to 1.6 s (3-5x). The linearity tests no longer use a wall-clock bound: they
  assert that allocated bytes grow at most 12x for an 8x input (`assertLinear`,
  `internal/decide/fieldtriage/guard_test.go:115-131`) and keep a 2 s cap on a label at the
  production 1,000-rune size (`guard_test.go:142`). An earlier note that this fix was unmerged was
  wrong. Not re-measured here: the speedup figures are the commit's own.
- **ft-c567ded5 follow-up: the rankfit objective is faster, bit for bit (merge e8f7726, commit
  4ac9260; 2026-10-21).** `softplusSigmoid` takes both the loss term and its gradient weight from one
  `exp` (`internal/rankfit/platt.go:209`, used at `internal/rankfit/fit.go:382`), and the
  per-pair weights are computed once into `m.pw` (`fit.go:322-323`, read at `:381`). Loss and gradient
  are bit-identical to the separate functions (`internal/rankfit/objective_parity_test.go:82,115`;
  `FitResult` hashes unchanged on 6 seeds, per the commit). The null-world test went 68.8 to 6.3 s,
  and under `-race` 144 to 31.5 s (figures from the build session that landed it; not re-run for
  this entry). Separately, the null-world tests run in parallel: commit 42c4f64, from another
  session, which gave the package `worldWith` (`internal/rankfit/fit_test.go:29`) so a test that
  wants another label model no longer assigns the shared `plantedShares`, and took
  `go test -race ./internal/rankfit` from 799.9 s (past Go's 10 minute default) to 167.6 s, a figure
  taken before the objective speedup. The GOMAXPROCS determinism check stays sequential, 8 repeats
  rather than 50.
- **ft-8cd27d93 B1-2: a `kbmatch` run that waits more than 10 s for another run exits busy
  (2026-10-21; design note from the build, kept).** The whole run holds the store lock
  (`kbmatchLockWait = 10 * time.Second`, `cmd/vani/kbmatchcmd.go:64`; `OpenLocked` at `:308`; `ErrBusy`
  at `internal/decide/kbmatch/store.go:39`), so the loser asks nothing that day and says so. Fail-safe by design.
- **ft-84d4fe25 A1-1: the DevPrism binary and tools hash are pinned for the process lifetime
  (Fable, delegated; 2026-10-21).** The daemon reloads the whole config per run, except the schedule
  and `devprism.binary` / `devprism.tools_hash`, which its scorer was started with: a change logs
  "applies after the daemon restarts" and the running value is kept (`cmd/vani/app.go:216-218`, table
  at `:232-246`). Restart the daemon to apply a DevPrism change.
- **ft-bafd7500 (Mac app), two accepted limits (2026-10-21).** `BlockingWork`
  (`macos/Sources/VaniApplyKit/BlockingWork.swift:13`) runs on a GCD concurrent queue whose width the
  system caps at about 90-100 threads: a 1000-call burst peaked +19 threads, and a short call queued
  behind 300 one-second calls waited about 3 s. `BankStamp` (size, nanosecond mtime, inode;
  `macos/Sources/VaniApplyKit/BankStore.swift:103-106`) cannot see an in-place same-size edit that
  restores the mtime (`cp -p`, `rsync --inplace -t`); `BankStore` writes replace the file by rename,
  so only a hand edit does this.
- **Process: no card filed through GitPulse can reach "done" from an agent session (2026-10-21;
  a tooling gap, not a Vani defect).** GitPulse gates "done" on a Manvi verification record, but
  Manvi's task store does not know GitPulse task ids (`devcouncil_verify_task`: "no task is checked
  out", and "no verification record exists for this task: Manvi's work.verify.task has not judged
  it"), so every card of the 2026-10-20 audit sits in `review`. The `review` column is not
  unfinished work: read each card's log for what was built and measured, and do not re-report it.

## Title prefilter (built 2026-10-19; live since the 2026-10-20 ranking audit, per RANKING_PLAN)

- **Enabling it: install the binary first.** `Parse` refuses unknown fields, so a
  `title_signals.read` in `config.json` makes every older `vani` fail to load the config. That
  includes `run-once`, the daemon and the Mac app's calls. The order: merge, rebuild and install
  `vani`, then run `vani prefilter` (it should print "off"). Next, add the `read` entries
  (docs/TRACKS.md shows them) and run `vani prefilter` again to see the count and false drops. A
  track's decider can carry them instead; `vani track use` copies them.
- **Measured precision (dry run on a 10:58 copy of the live ledger, with the approved lists).**
  1,313 of 2,663 live postings would be dropped. d1-ultra had read role_fit on 270 of the
  postings it drops: mismatch_domain 232, mismatch_seniority 21, adjacent 17, strong_fit and
  partial_fit 0. `Principal` (43 live) and `Distinguished` have no model reading in the ledger.
  They are kept on what the words mean, unmeasured. Re-run `vani prefilter` after a change to the
  lists; any strong_fit or partial_fit it lists is a false drop.
- **Reversal.** `vani retriage --title-drops` returns the title drops that the current rules no
  longer drop.
- **The track deciders have no `read` entries yet.** `drafts/deciders` is personal and outside git,
  and this session's write gate could not edit it. If the owner runs `vani track use ai-engineer`
  or `ml-inference-systems` without them, the config's `read` entries are cleared, since
  `title_signals` is copied as is. To fix, paste the `read` block from TRACKS.md into each file's
  `title_signals` and run `vani track show <id>`, which checks it.
- **Outage detection.** A title drop is no backend reading. It does not reset the unread
  breaker, and it does not stop a phase in which no backend read anything from failing
  (`pipeline.AdvancePlan.TitleDrop`).
- **"VP" is a rank at banks, not a role (2026-11-12, config edited; schema change needs the
  owner).** In the live config, `VP` and `Vice President` were manager match words. They dropped
  344 postings on the title alone, nearly all individual-contributor roles at Goldman Sachs,
  JPMorgan, AQR and Citi ("Software Engineer, Vice President"). These words now sit in their own
  manager read, after the Manager/Director/Head of/Chief read. That read has an `unless` list of
  nouns for a person's job (Engineer, Scientist, Researcher, Analyst, Associate, Architect,
  Developer) and specific work phrases (Software Engineering, Quantitative, Machine Learning,
  Applied AI, Engineering Lead, and others). A title it abstains on goes to the decision model. It
  never gets another value, and "VP of Engineering" stays dropped. Measured by
  `vani retriage --dry-run --title-drops` on the live ledger with the old and new configs:
  - 154 of the 344 return, all bank individual-contributor roles except Mistral's
    "VP, Global Developer Relations", which the model now reads.
  - No other company's executive VP returns.
  - The rest stay dropped: bank governance, data-management and risk roles, and executive VPs.
  - "Chief of Staff" and the "Senior / Principal" spellings joined the staff_plus read's `unless`.
    The 59 Chief of Staff roles now read as manager ("Chief") and stay dropped. `staff_plus` is
    a rank penalty, not a drop.
  - "Director" was measured the same way and left alone. Its 1,104 drops are real directors,
    except a handful of bank "Executive Director" engineers far above the target level.
  - The backup is `config.json.bak-2026-11-12-vp-unless` beside the config.
  - The remaining gap is structural: what separates a bank's VP from an executive VP is the
    company, and `TitleRead` has no company scope. Adding a company list to a read (`companies`
    or `unless_companies`) changes the config schema, and older `vani` binaries would refuse
    the field. Owner's call.

## Run speed (applied 2026-10-19, measured on fakes only)

- **Why:** a run advanced postings one at a time and waited for the d3-mini shadow on each:
  about 4.5 s per posting on 2026-10-19 against about 1 s on 2026-10-18 without it.
- **Owner's choices:** option A, `decide.shadow_every` = 12; `decide.Router.ShadowSample` added
  in the decide module; up to 3 calls past the OpenRouter daily cap with 4 workers is acceptable
  (`DailyCap.Allow` and `Charge` are separate steps; `TestAdvanceConcurrentSpendCapHolds`).
- **What changed:**
  - `advance_concurrency` (default 4): `pipeline.Advance` starts postings in rank order and counts
    results on one goroutine. A stop starts nothing new and waits for the postings in flight.
    The unread streak can admit up to workers-1 extra attempts.
  - `decide.shadow_every` (default 12): hash sample by posting key (`cmd/vani/shadowsample.go`).
    A local shadow allows server `parallel` + 1 calls, and a sampled posting is skipped while
    that is full. Unsampled and skipped postings carry no shadow keys, which `vani eval` reads as
    not asked. `TestGatedShadowChangesNoDecision` checks that statuses and triage annotations
    match a run with no shadow.
  - Ordering: title rank, then freshness, then ledger order (`cmd/vani/advanceorder.go`).
- **BenchmarkAdvance** (fakes at 1/100 of measured latencies: d1-ultra triage 0.65 s, d3-mini
  3.2 s at parallel 1, notes 0.35 s, scoring 0.02 s assumed; 96 postings; M5 Pro; real s/posting):

  | run | s/posting | shadowed / busy-skipped per 96 |
  |---|---|---|
  | before: 1 worker, shadow every posting | 3.76-3.82 | 96 / - |
  | before: 1 worker, no shadow | 1.17-1.25 | - |
  | 4 workers, no shadow | 0.30-0.43 | - |
  | 4 workers, shadow every posting | 3.29-3.88 | 96 / - |
  | 4 workers, one in 12, 1 slot | 0.32 | 5 / 2 |
  | 4 workers, one in 12, 2 slots (shipped) | 0.34-0.35 | 7 / 0 |
  | 4 workers, one in 4, 2 slots | 0.48-0.49 | 14 / 10 |

  The 1-slot row is why the limit is parallel + 1: at about 80% shadow load a no-queue slot loses
  a large share of the sample (Erlang-B), and a waiting call costs about 0.01 s per posting. The
  sample is 7 postings per run, so the busy-skip rate is a small-sample figure.
- **Not verified:** no live run (not to be run against the live config by this work); the
  live d1-ultra and llama-server latencies under concurrency, and DevPrism's scoring time.

## Answer and job dedup, fill speed (applied 2026-10-19, uncommitted in the main checkout)

- **What changed:**
  - **Bank store** (`BankStore.swift`): bank.json is the source of truth, and SQLite is resynced
    to the same revision. Before this, a missed mirror write followed by a capture rewrote
    bank.json from stale SQLite rows.
  - **Capture** (`conceptKey`/`findOwner` in `extension/src/bank.ts`, `Concept.swift`): a
    capture lands in the existing answer for the same question, with the new wording added.
    Both languages replay `test/vectors/concept.json`.
  - **Answers page:** "Find duplicates" merges in one validated `store.update`.
  - **Jobs** (`reconcile_identity.go`, `neardup.go`): before triage, Reconcile marks Duplicate
    for the same job-id URL, for the same company/title/location on two ATSes, and for a
    near-identical JD at the same place. A different place is only `dup.sibling_of`, and a
    partial match is only `dup.candidate_of`.
  - **Fill:** match index, MutationObserver waits (every document and shadow root the scan
    walked), a 2 s bank memo, and up to 3 rounds for dependent fields.
  - **Revive** (`reconcile_revive.go`): a Duplicate that is still listed comes back Live when its
    survivor is Dead or gone, and it then demotes any live twin it outranks. A weak posting is
    never made a duplicate of a Dead ATS record (`atsFor`).
- **Applied on the owner's go-ahead ("keep persistent connection; Batched job-ledger; Sharing
  triage results"):**
  - **Persistent port** (`extension/src/nativeport.ts`): bank ops go over one `connectNative`
    port, matched to replies in FIFO order. A timeout poisons the port, so the next call
    reconnects. Slow ops (draft, jobFind, jobMark, jobsIngest) and Safari keep one process per
    message. Host time per call drops from 6-8 ms to 0.06-0.11 ms.
  - **Host idle exit:** the host no longer exits on idle while a frame is waiting on stdin.
  - **`Ledger.AppendBatch`:** one fsync per batch, all-or-nothing on validation. 1,000 events
    take 4.85 ms instead of 4,569 ms. Near-dup's first pass takes 174 ms instead of about 3 s.
  - **Keep triage across a near-identical edit** (`editkeep.go`): kept when shingle Jaccard is
    at least 0.90, with the same role title and place, and no changed shingle that holds an
    authorization, work-mode or seniority term. At most 3 kept edits in a row, then triage is
    asked again.
  - **Sibling triage copying: not built.** On the bench ledger, 0 of 201 siblings had a twin
    dropped on a JD-content slot. Asking d1 only the location slots saves under 2% of a call.
- **Embedding layer,** on branch `claude/wizardly-curie-dbba78` (`56fced3`, `dfde033`, `17e877b`;
  cut from rank-relevance):
  - **Code:** the vector cache, `vani answers similar --json`, and a lexical veto (a one-word
    swap or a contrast word stays "possible").
  - **Cutoffs:** "likely" at 0.95 and "possible" at 0.88, measured on 106 labelled pairs with no
    false merge at "likely".
  - **Adapter:** the near-dup cosine adapter embeds the title too.
  - **Merged** on `claude/wonderful-hawking-3e840a`: rank-relevance, then that branch, then main,
    then the wiring. `runOnce` passes `nearDupSimilarity` (`cmd/vani/semanticwire.go`) as
    `NearDupOptions.Similarity`. With semantic matching off, a model that will not load, or a
    build without `-tags tessl`, it is nil and the stage runs on shingles alone
    (`neardupsim_test.go`). Until that branch reaches main, the Answers page says
    similar-wording grouping is unavailable.
  - **Done (branch `claude/neardup-sim-budget`, on top of `claude/wonderful-hawking-3e840a`):** a
    slow cosine (a cold vector cache) no longer spends the stage's 2 s deadline. The readings
    share a budget of their own, `NearDupSimilarityShare` (half) of the deadline, and a breaker
    stops them after `NearDupSimilarityBreaker` (3) errors in a row. Pairs past either are left
    without a reading and counted (`SimilaritySkipped`, `SimilarityBudgetSpent`,
    `SimilarityBreakerOpen`); the shingle pass finishes, with the outcomes of a run without the
    cosine (`neardup_simbudget_test.go`). A cut from the stage's own deadline is `Partial` as
    before, and `PartialInSimilarity` says whether it came during a reading.
  - **Open:** the budget protects the shingle pass only from the cosine's share. A shingle pass
    that needs more than the other half of the deadline can still be cut during a reading
    (`PartialInSimilarity`). How long the shingle pass alone takes on a large ledger is not
    measured yet.
  - **Open:** a daily run loads the model up to three times: near-dup, the warm before the advance
    phase, and the warm before the digest. Each load takes 1-2.5 s.
  - **Open:** the cosine only reads pairs the shingles already found (overlap at least 0.60). A
    reworded re-post under that overlap gets no annotation.
- **Near-dup audit** (build/rsi-bench-state ledger copy, 2,639 live records):
  - Before the fix, 70 shingle Duplicates were written, 43 of them with different raw titles.
    Most were different jobs on one templated JD:
    - seniority ("Staff" vs "Senior Staff");
    - bracketed team or term ("(Fintech)"/"(Healthtech)", "(Summer 2027)"/"(Winter 2027)");
    - remote roles in other places, because every remote posting compared equal.
  - Now a Duplicate needs the same `roleTitle` and the same places, remote included (since
    2026-12-05 a job board's copy of an employer posting needs only places that do not conflict;
    see "Duplicates of employer boards"). The run gives
    8 Duplicates, and all 8 are the same job. There are 160 candidates and 201 siblings, and a
    rerun writes nothing.
  - Tests: `TestNearDupDifferentRolesOnOneTemplateAreNeverDuplicates` and
    `TestNearDupRemoteRolesInDifferentPlacesAreSiblings`. Both failed when the fix was mutated
    back to the old rule.
- **Known limits:**
  - A Mac-app edit can take up to 2 s to reach a fill (the memo window). The persistent port
    removed per-call spawn cost, so this memo is now the main source of staleness. A host push
    was designed and deferred: about 60 lines of Swift, and the `notify` key is reserved.
  - Whether an idle open port keeps the MV3 worker alive in current Chrome is not tested.
    Correctness does not depend on it, because a closed port reconnects.
  - A write sent within microseconds of the host's idle exit is rejected loudly; a read is
    retried.
  - The Answers merge sheet and the Jobs duplicate badges were not checked on screen. They
    compile and their logic is tested. The app was launched against a synthetic bank
    (`tmp/ui-store`), but the session could not bring it into the user's full-screen Space.
  - Fixed and checked at runtime: the app's Safari state check logged "data race detected" at
    launch. SafariServices declares that completion handler `NS_SWIFT_UI_ACTOR`, so a closure
    literal passed to it was inferred `@MainActor` but was called on a background queue.
    `AppModel.safariState` and `AppModel.showSafariSettings` now pass a plain `@Sendable` value
    instead. The startup log went from 2 warnings to 0, which checks `safariState` only.
    `showSafariSettings`'s handler is not main-actor in the SDK, so its change is precautionary
    and was not exercised at runtime. There is no unit test; the evidence is the relaunch log.
- **Leftovers removed (2026-10-29).** The scratch benches, stores and scripts under `tmp/`
  (including `tmp/ui-store/`) were deleted with the rest of `tmp/`, and branch `embed-similar` is
  gone.

## Triage backlog and Workday coverage (2026-10-19, branch no-gaps)

- **Why NVIDIA, Adobe and Broadcom got no triage.** The 09:57 run in `.state` predates `58e8f9c`
  (freshness order, 11:07), so it advanced in `ledger.All()` key order: every `wd:` key sorts last,
  and the cap and the cancel (13:36) came before any of their 127 postings. The bundled app helper
  (17:36) has the freshness order. No code change was needed for this part.
- **Undated postings sorted last forever (fixed).** Greenhouse `first_published` was read only from
  `365a405` (07:46), and an unchanged listing wrote no event, so 1,051 Databricks, Scale AI and
  Together AI postings stayed undated and sorted after every dated posting. Reconcile now writes a
  `re-dated` event (status and annotations kept; `Summary.Redated`) when a same-content posting
  stored undated is listed with a date. A stored date is never moved, and a dropped posting gets no
  event. Checked on a copy of the live ledger with live listings: 1,051 undated live postings → 10
  (Databricks 861, Scale AI 179, Together AI 78 re-dated). Tests: `redate_test.go`; the parity test
  now varies `PostedAt` and requires the re-dated path.
- **Title rank was off.** `titleRank` reads only `title_signals.include`/`exclude`, and the live
  config had only `read`. The owner approved an include list (LLM, AI Engineer, Applied AI, Machine
  Learning, ML, Inference, GPU, CUDA, Performance, Agent, GenAI, Backend, Systems, New College Grad,
  Intern), now in `.state/config.json`. Both the bundled helper and this branch's `vani config check`
  accept it.
- **Workday per-board cap (owner's choice: a higher per-board cap; "increase the cap if needed").**
  `Board.max_postings`, Workday only, 1..`sources.MaxPostingsCeiling` (10,000); zero is
  `workday.MaxPostings` (5,000). It is the board's listing limit: a board whose own count (its
  total, or its facets past the 2,000 window) is over it fails before paging, never truncated.
  Workday stops counting one query at 2,000: a larger board reports `total: 2000`, and offsets 2000
  and 2020 return the first page again (checked live on NVIDIA). The adapter
  (`internal/sources/workday/crawl.go`) fails a listing that serves its first page again or a page
  with nothing new, and lists a larger board by splitting it on one of its facets, as
  `extension/src/crawler.ts` does. Cost: listing is a request per 20 postings. Detail requests are
  bounded apart from it at `workday.MaxDetails` (300) per board per run. Stored postings are reused
  (a thirtieth re-read a day), new ones the title rule drops are not fetched, and the rest wait for
  the next run. NVIDIA "LLM" lists 431, "inference" 443, "deep learning" 1,008, "TensorRT" 136, "new
  college grad" 73 (live totals, 2026-10-19).
- **Open:**
  - The config loader refuses unknown fields, so `max_postings` cannot go into the live config
    until a build with this branch is installed in `Vani Apply.app/Contents/Helpers/vani`. The
    bundled 17:36 helper would reject the whole config.
  - Eightfold (Microsoft, Qualcomm): the cap is now 500 positions per board with at most 100
    detail requests a run (`eightfold.MaxPostings`, `MaxDetails`); `max_postings` is still
    refused there (it is Workday and Oracle HCM only), and the deep offsets the larger cap
    relies on are unseen live.
  - Intel's board listed 35 postings through this adapter at 21:00 but none during the 09:57 run.
    The cause went to stderr only; the per-board run record (`claude/focused-diffie-81a9b8`) keeps it
    from the next run on.
  - d1-ultra answered 44 HTTP 429s, 30 timeouts and 28 HTTP 502s in that run. Jev already retries
    with backoff and honours Retry-After; nothing here paces the four workers together.
  - **NVIDIA's board after install (measured 2026-10-19, listings only, no details).** Distinct
    postings as terms are added: "new college grad" 74, + "LLM" 497, + "inference" 716, +
    "TensorRT" 729, + "CUDA" 984, + "deep learning" 1,477. Recommended: `search` "new college grad",
    `searches` ["LLM", "inference", "TensorRT", "CUDA"], `max_postings` 1200 (984 now, about 22%
    headroom). This was measured before the facet split. With it
    (`claude/relaxed-burnell-e60996`), the whole board (about 2,750, no search) fits the default
    limit of 5,000. It lists in 16 queries and about 150 requests, and spends at most 300 detail
    requests a run. Tested on a fake NVIDIA-shaped board only, not run live from the daemon.
  - **At merge, with the uncommitted jobsIngest work in the main checkout:** the `re-dated` case
    goes once into the shared `reconcile(..., full bool)` loop that `Reconcile` and
    `ReconcilePartial` both call, before `default`. Add a `reconcile_partial_test.go` case: posted
    date missing, then supplied, gives `re-dated`. The Workday save guards must compare against the
    board's effective cap: in Go, `workday.CheckSize` (`claude/relaxed-burnell-e60996`, which replaces
    the main checkout's uncommitted one) does, by `capFor`. `extension/src/crawlrun.ts`
    (`DAEMON_WORKDAY_MAX = 200`) must become 5,000 (`workday.MaxPostings`), since a board saved from
    the extension carries no `max_postings`.
    **Done at the merge (`2841b02`, 2026-10-19).** The case is in the shared loop, and the test is
    `TestReconcilePartialRedatesAnUndatedScrape` (`redate_test.go`). The main checkout's
    uncommitted `CheckSize` gave way to the branch's `checksize.go`. `DAEMON_WORKDAY_MAX` is 5,000.
  - **Workday detail reuse:** a stored posting is re-read only on its turn (once in 30 days, when the
    run's 300 detail requests are not all spent on new rows), so an edited description can go
    unseen for up to a month. New postings the title rule drops are never fetched or stored, so
    `vani prefilter` and the ledger do not count them. A board fails rather than defer rows when
    a stored posting's URL does not match its listed path.

## Shadow evaluation (applied 2026-10-19, not yet measured on the live ledger)

- **Three gaps in what `vani eval` could tell you, fixed on the owner's go-ahead ("apply all",
  T = 0.4).** Found by a read-only audit and re-verified in code. Use `vani bench local` to compare
  candidate models offline; this section is about the live shadow's record. Context and the 382/382
  reproduction: "d1-3B against your own labels" under Unverified.
  - **Run output.** `runOnce` prints `vani: shadow "<name>": N call(s) or slot(s) failed, timed out
    or came back unusable this run` after the advance phase when `Router.ShadowErrors()` is nonzero
    (`cmd/vani/shadowerrors.go`). The count is per run and includes slots the shadow left out.
  - **1. A failed shadow is recorded.** `decide/router.go` `compareShadow` now sets every slot of
    `RouterAnswer.Shadow` to `Unavailable` (detail `auth`, `deadline` or `error`, tagged
    `;backend=<shadow>`) when the shadow errors, panics or times out, so `Shadow` non-nil means
    "was asked". `OnDisagree` fires only for a shadow that read the slot (`Answered` or
    `Abstained`): an outage, a refusal or a `Failed` reading is not a disagreement (the last is a
    narrowing: a shadow value outside the slot's options used to fire it). No new annotation keys:
    `triage.<slot>.shadow_reading=unavailable` and `shadow_backend` are the existing ones,
    `pipeline.Unread` ignores them, and nothing validates the value set. `vani eval` now counts
    those postings as asked, shows them in a "shadow unavailable" column, and the existing
    no-worse-coverage rule applies to them. Tests: `decide/router_test.go`
    (`TestFailedShadowIsRecordedUnavailable`: error, auth, panic, timeout; `OnDisagree` silent, one
    `ShadowErrors` per failed call; `TestOnDisagreeNeedsAShadowThatRead`; the two old assertions
    that `Shadow` stays nil were rewritten), `pipeline/triage_annotations_test.go`,
    `eval/paired_test.go`. Failures from runs before this change are not in the ledger and cannot
    be recovered; the report says so.
  - **2. The shadow is named after its model.** `config.Local.BackendName()` gives
    `local-<model>-<combined|per_slot>`, where `<model>` is the GGUF file name without `.gguf` when
    Vani starts the server (the file is what differs between quantisations) or `decide.local.model`
    otherwise, normalised like `config.BackendName`. It is `shadow_backend` in the ledger and keys
    the eval, so two models, or one model asked two ways, are separate Promotion and Shadow rows,
    each needing its own 30 labels (the Shadow table was keyed by slot only and pooled them too).
    **Limit: 32 bytes** (`jev.MaxNameBytes`); `config.Validate` rejects a longer name instead of
    truncating. `local-vllm-d3-mini-q8_0-combined` is exactly 32, so a longer GGUF file name
    (a version suffix, say) fails `vani config check`; shorten the file name. An OpenRouter model
    named `local-...` is refused. `vani bench` names its backend `local-bench`. Rows recorded
    before this stay `local` (append-only): the 382 d1-3B Q8_0 combined postings; the report labels
    that row as recorded before the model was named. `benchCases` skips any primary that is a local
    shadow (`config.IsLocalShadow`). Alternative not taken: separate `shadow_model` /
    `shadow_questions` keys (no length limit, two more contract keys).
  - **3. The verdict is paired.** `eval/report.go` `Promotion.Verdict`: the 30-label floor and the
    no-worse-coverage rule are unchanged, then a comparison on the postings both answered (at least
    30), counting those where exactly one matched the label (`PrimaryOnly`, `ShadowOnly`). It needs
    at least 10 such postings (`MinDiscordant`) and a one-sided 95% exact (Clopper-Pearson) lower
    bound on `ShadowOnly / (PrimaryOnly + ShadowOnly)` of at least `T = 0.4`
    (`PromotionBound`), computed with stdlib `math`. Reference bounds, computed independently of
    the code and checked in `TestLowerBound`: 15 of 20 gives 0.544 (promotable), 12 of 20 gives
    0.394, 10 of 20 gives 0.302, 25 of 50 gives 0.376 (all not), 10 of 10 gives 0.741. Consequence
    to know: a shadow that matches the primary on nearly everything has few disagreements and
    reads "insufficient disagreements", never "promotable"; and a tie on 20 disagreements no
    longer promotes.
  - **Verification (2026-10-19).** `go build ./...`, `go vet ./...` and
    `go test -count=1 ./cmd/... ./internal/...` in Vani pass, and
    `go test -count=1 github.com/bharathvbcr/decide/...` passes (decide, jev, lappi; the router
    tests also under `-race`). Not done: a live `vani eval` over the real ledger, a live run with a
    failing shadow, and `vani config check` against the live config (its GGUF file name must fit
    the 32-byte limit above).

## Structural

- **Decide module location.** Fixed (2026-11-16, PR #8). `decide` is the nested module `decide/`
  in this repo; `go.mod` replaces it with `./decide`, and a `go.work` must `use ./decide`
  (`scripts/test.sh` and `scripts/bootstrap.sh` refuse an outside copy).
- **Manvi pin.** `go.work` uses the local Manvi checkout (main at ccbe4ed on 2026-10-18), while
  Jarvis pins 5dbf47c. Add a lock file and a check.
- **`vani status --json` re-reads decide's spend file.** `decide.DailyCap` has no reader (only
  `Allow` and `Charge`), so `readOpenRouterSpend` (`cmd/vani/statuscmd.go`) parses the
  `{"version":1,"days":{day:{key:usd}}}` format itself. A test writes the file with the real
  `DailyCap`, so a format change fails there. The fix is a `DailyCap.Spent(key)` accessor in
  `decide`, then delete the parser.
- **Skipped daily runs are history, not last.json** (2026-10-23). A slot more than 6 h late writes
  `runs/history/<id>.json` with outcome `skipped`, the slot time and how late it was. `runs/last.json`
  stays the last run that started. `vani status` adds `last_skip` when that slot is newer than the
  last real run, and the Pipeline tab says "A daily slot was skipped" instead of "No run in over a day".
- **`internal/vault` is built but not wired (left as is, Fable D21, 2026-10-19).** Nothing imports
  it. It implements `resume.HeaderSource` (`internal/resume/tools.go`), and
  `internal/rule7/boundary_test.go` already gates it as a package the decision code may not import.
  `resume.Client.Synthesize` was removed 2026-10-23 with the DevPrism resume path (`vani resume`
  now builds with rkb, whose header comes from the bank), so `HeaderSource` has no caller left
  but the vault itself: either delete the vault and `Header`/`HeaderSource` together, or keep
  them for a header Vani would supply. It brings personal data into the resume path and needs the
  owner's go-ahead. Until then it is kept: its allowlist is sealed (`Allowed()` returns a copy) and
  it refuses with `ErrNoKeychain` off macOS.
- **`vani resume` on rkb (2026-10-23).** Built (docs/RUNTIME.md, "Building a resume"). Open:
  - `kb.vm_report` is not a config key: the validator report is guessed from `kb.code_root`
    (`resumeVMReport`). Without one, figures with no manual verification are dropped as unverified.
  - Done (verified 2026-10-25): `JobKind.resume.usesModel` is true and its timeout is 375 s
    (`Agent.swift`); the extension's `OWN_TEXT` lists `kb`, `lint`, `fit` (`resume.ts:256`); the
    untrusted-marker regexp has one production owner (`llmbackend/unmark.go:16`, which
    `rkbresume` calls).
  - The agent's PATH is the system folders: `pdftotext` is found in Homebrew's prefixes by
    `rkbresume`; Chrome by rkb's own list.
  - Copies to fold: `rkbresume.Runner` (stdout and exit code) could replace `kbsync.Runner`. (The
    claim-token regexp is folded: `kbsync.TokenRe` is the one copy.)
  - An education entry with org and dates is a job to `kbsync.KindOf`, so if one ever gains an
    eligible bullet it becomes placeable in the work history (`rkbresume.canHold`). Today no
    education bullet is eligible.
  - Resume Studio (2026-10-25): per-job tailored resumes. The CLI (`vani jobs resume build|render|
    show|use|revalidate`), the store and the owner's decisions are in docs/RUNTIME.md, "Resume
    Studio". Still open: the pool is about the base resume until rkb round-2 review runs (`vani kb
    sync --dry-run`: 17 entries / 36 slots; the career/ session's handoff); the Swift app has the
    client, model, card, bind-and-log and the Studio window (macos/README.md, "Resume Studio"; what
    only the running app can confirm is under its "Verification & known limits"), and the extension's keyed path, the
    agent's `resumeJob` and header removal step 2 are done; the Studio's preview cannot select a
    bullet by clicking it (that needs scripts in the page, which stay off); a build
    that falls back to base is kept but never current over a real version; marks' sent version and
    `vani migrate rekey-*` moving the resume folder (keyed by the key's hash); the app and CLI
    binaries must be rebuilt and reinstalled together before the first `use` (marks with
    `resume_version` read as corrupt to an older binary, and now records of schema 2, which
    carry the redraft's instruction, scope and locks). The redraft (`build --from/--scope/--lock/--instruction`),
    `diff`, `current`, the orphan-aware retry and the per-version figure check are in RUNTIME.md; the
    app has the Redraft sheet, the versions and coverage panels, the career-session hand-off, the
    quit prompt and the explicit pool rules (macos/README.md; what only the running app confirms is
    listed there); fit orphans reach the app only through the fit note's text (`(orphan b1, ...)`), not a
    field of the version;
    the estimate types of `jobs resume build --dry-run` and `jobs retriage` are one (`llmestimate.go`).
    Open: `jobs resume show` spends most of its 0.6 s reading the job's keywords (`jobs show` alone is
    0.4 to 0.5 s), not rkb (docs/RUNTIME.md, "Figures").
- **Jev naming left after the Liquid D rename (2026-10-20, branch `liquid-d-rename`).** The decision
  model is Liquid D (`liquid/d1-ultra` over OpenRouter). `config.Default()` (what `vani init`
  writes) now names it and, by the owner's call, no llm: tests that need one set `testLLM`. And
  `kbmatch.backend` `"jev"` is now `"openrouter"`: the old value still loads, `vani` warns about it,
  `--backend jev` still works, and saving writes `"openrouter"`. Stored kbmatch answers keep the
  backend they recorded, so old ones say `"jev"`. A `KBMatch` built in Go with `"jev"` and saved
  as it is still writes `"jev"`. No live path does that, since loading and the flag both
  normalise it. Three names stay on purpose:
  - `<state dir>/budget/jev.json` and its spend key `jev`. `decide.DailyCap` re-reads the file on
    every call, reads a missing file as nothing spent, and takes no cross-process lock. So no
    rename is safe while a daemon or an older binary still holds the old path: it would start the
    day at zero, a second full cap. `TestOpenRouterCapFileKeepsItsName` and the two spend tests in
    `cmd/vani/openrouter_budget_test.go` pin the name. Renaming it first needs a flock in
    `DailyCap`, then a migration that merges the two files' days.
  - `decide/jev`, `jev.Config` and the `.Jev` reading fields. These are the OpenRouter Decisions
    API client, and renaming them is a cross-repo contract change.
  - `eval.LegacyOpenRouterName` and the `jev_*` config aliases, which exist for old data.
  The file name `internal/decide/kbmatch/jev.go` could become `descriptions.go` the next time that
  package is touched.
- **`JobsClient.call` and `PipelineClient.status` are the same twelve lines** (run vani, bound,
  decode `{"error"}`). Extract one `VaniJSONCall` in `VaniApplyKit` when `Jobs.swift` is next
  touched.

## Unverified (Phase 0)

- **Picked notes have not run live (2026-10-18).** Notes are now reasons that d1-ultra picks from
  `<state dir>/reasons.json` (`internal/decide/jdreasons`), replacing a Claude turn per posting.
  The live catalog (14 fit, 14 gap, 13 check) was drafted in a Claude Code session on 2026-10-18
  and installed with `vani reasons import`, because `vani reasons draft` needs Claude and the
  Keychain key is refused until `ANTHROPIC_WORKSPACE_ID` is set. Its `drafted_by` says so. Not
  measured: how well d1-ultra picks among up to 16 options per category, and what
  a three-question call costs. The design gives one pick per category; a yes/no question per reason
  (several scored picks per category, about 15 times the questions per call) was not built.
- **`typesafe/jev-1.13` not tested, and not in use (owner's call, 2026-10-19).** The owner runs
  `liquid/d1-ultra` (below), so no four-question request was ever sent to jev-1.13. It stays
  `decide/jev`'s `DefaultModel` and the model in `TestRequestShapeGolden`
  (`decide/jev/jev_test.go:86`). A config that leaves `decide.jev_model` empty, or sets jev-1.13,
  runs untested against the four-slot question. (2026-10-20: `vani init` now writes
  `liquid/d1-ultra` as `decide.openrouter_model`, and Vani always passes its model, so the decide
  module's default reaches no Vani call; whether to change that shared default is the owner's.)
- **Lappi does not serve the triage families; nothing to calibrate yet.** Checked 2026-10-18,
  read-only. Lappi-decision has no `career.jd_triage` family. It registers the four single-slot
  families (`crates/qd-prep/src/synth_career.rs:57-66`), and its generator is written. All four are
  `task_not_trained` in `docs/caller-contract.md` (rows at lines 85-88) and stated zero-train in
  `data/decisions/v6-allocation.json` (`stated_zero_train_families`: "no pool is built or trained. No
  R2 cap has been ruled"). There is no train cap, so no calibration entry exists. The export
  calibration gate refuses a family without one (`crates/qd-export/tests/calibration_gate.rs`).
  Both copies of the client require and parse `score` (the margin) and `conformal_set`
  (`decide/lappi/client.go:125, 442-487`; DevCouncil `devcouncil/lappi/client.go:124-125, 441-476`), so
  the calibration fields are supported on the client side. The fixture copies match
  (sha256 `0cf04ad7...`, both sides). Rechecked: no `qd` on PATH, `~/.cargo/bin` or
  `/opt/homebrew/bin`; no `~/Library/Caches/qd/` (the default socket dir); no launchd agent; no `qd`
  process. Nothing reads Lappi until an R2 cap is ruled and the four families are pooled, trained,
  calibrated and served.
  **Superseded 2026-11-13 (read-only check):** the four per-slot `career.jd_*` families are still
  zero-train in `v6-allocation.json`, but Lappi v2's job model is now its own lane in Lappi-decision
  ("Lappi V2 job model training plan"). J3 is done (`HANDOFF/job-model-j3-2026-11-12.md`, ledger
  `job-model-j3-2026-11-12.jsonl`, code e16d29d7): a pool of 4,703 train lines and a decidability
  report (jd sponsorship classes decidable; role_fit strong_fit undecidable everywhere). J4 waits on
  owner questions q1 (unredacted text for head arms, default no) and q2 (train the single-reader
  pools, default not trained). Still no `qd` binary, socket or process on this Mac. The Vani side of
  the swap is built; see RANKING_PLAN row 6.
- **d1-3B against your own labels.** `.state/config.json` runs d1 (`decide.local.server`) as the
  shadow. The ledger holds d1 shadow readings for 382 postings that d1-ultra read (all four
  slots answered by both). The verdict is `vani label` then `vani eval`, and it needs at least 30
  labeled postings that d1 was asked about. Neither the 12-slot synthetic check below nor the
  agreement numbers that follow are evidence for promotion.
  - **Agreement with d1-ultra on real postings (2026-10-19, `vani bench local`, 382 postings, no
    labels).** `vani bench local` replays postings the primary read through a local model with the
    run's exact request. It reproduced the recorded shadow 382/382 on every slot, so the request
    matches production. d1-3B Q8_0 agreed with d1-ultra on:

    | slot | agreement |
    |---|---|
    | sponsorship | 346/382 (90.6%) |
    | role_fit | 236/382 (61.8%) |
    | work_mode | 233/382 (61.0%) |
    | seniority | 202/382 (52.9%) |

    Latency was p50 735 ms and p95 956 ms per posting (four combined questions, Metal), and the
    server started in 5.0 s. The synthetic 0.3 s does not hold on real posting lengths.
    - Where d1-3B disagrees:
      - It reads senior roles as mid (88 times).
      - On role_fit, the costly direction is mismatch_seniority → strong_fit (21 times).
      - It answers not_stated where d1-ultra read onsite (78) or a sponsorship stance (35). Those
        misses are conservative.
    - Where d1-ultra was confident (p ≥ 0.9), d1-3B agreed on role_fit 77/78 and on seniority
      43/46. Most disagreement is on postings d1-ultra itself was unsure of (role_fit p < 0.5:
      58/172 agree).
    - Agreement is not accuracy. Either side can be wrong.
    - The JSON report is `build/bench-d1-3b.json` (gitignored).
  - **vllm-d3-mini against the same 382 postings (2026-10-19, `vani bench local --batch 8192
    --parallel 1`).** The model is `ggml-org/vllm-d3-mini-GGUF` `vllm-d3-mini-Q8_0.gguf`
    (5,157,835,200 bytes, sha256 `214d44cc…793f93d`, matching Hugging Face). It is 4B, built on
    Qwen3.5-4B, and Apache-2.0. The owner approved the download. It is at
    `build/models/ggml-org-vllm-d3-mini-GGUF/` (gitignored) because the workspace gate refuses
    writes outside the repo. llama.cpp 0.7.0 served it over `/v1/systemone`, with no failed
    posting.

    | slot | d1-3B | d3-mini |
    |---|---|---|
    | role_fit | 236 (61.8%) | 296 (77.5%) |
    | seniority | 202 (52.9%) | 303 (79.3%) |
    | sponsorship | 346 (90.6%) | 336 (88.0%) |
    | work_mode | 233 (61.0%) | 218 (57.1%) |

    Each cell is agreement with d1-ultra out of 382.

    - **Latency:** d3-mini runs at p50 3.2 s and p95 4.5 s per posting, against d1-3B's
      0.74 s and 0.96 s, so about 4.4× slower. The flags also differ: d1-3B ran with `-np` auto
      and the default batch, d3-mini with `-np 1 -b/-ub 8192`.
    - **The costly error mostly goes:**
      - role_fit mismatch_seniority → strong_fit falls from 21 to 6.
      - seniority senior → mid falls from 88 to 27.
    - **Its own probability separates its errors from cloud agreement.** With local p ≥ 0.5:
      - role_fit agreed 148/148;
      - sponsorship 298/299;
      - seniority 176/185;
      - work_mode 108/112.

      Below 0.5, role_fit agreed 148/234.
    - **Where it trails:** its losses on work_mode and sponsorship are not_stated answers where
      d1-ultra read a stance: onsite → not_stated 92, hybrid → not_stated 45, sponsors_visa →
      not_stated 28. These misses are conservative.
    - Report: `build/bench-d3-mini.json`. Agreement is not accuracy. `vani label` and
      `vani eval` decide, and d3 is a new candidate under Lappi-decision's pre-registration,
      which names d1-3B only.
    - **d3-mini is the run's shadow since 2026-10-19 (owner's go-ahead).**
      - `decide.local.server` gained `batch_size` and `parallel`, and the run passes them to
        llama-server (`TestLocalServerGetsBatchAndParallel`).
      - `.state/config.json` now runs `vllm-d3-mini-Q8_0.gguf` with `batch_size` 8192 and
        `parallel` 1, and passes `vani config check`. Its deprecated `jev_*` keys were renamed to
        `openrouter_*` in the same edit.
      - A bare `vani bench local -n 20` started exactly that server, on Metal, and answered 20 of
        20 postings across four companies (p50 2.9 s).
      - Shadow readings recorded before the switch are d1-3B's. Until the per-model shadow id
        lands, `vani eval` pools them with d3's.
      - The model file lives in the gitignored `build/models/`. Moving it to
        `~/Code/research/models/` means updating `model_path`.
    - `vani bench local -n N` with N below the population now takes postings round-robin across
      companies (`TestBenchCasesSpreadAcrossCompanies`). It used to take the first N in key
      order, which is one company's.
    - Insight cost: one `vani jobs list` (keywords for every browsable posting, blurb learning,
      scores, sort) took 0.48 s for 5,000 postings of 6 KiB (`BenchmarkJobsInsight5000`,
      `TestJobsInsightScalesTo5000Postings`).
    - `ggml-org/vllm-d3-flash-GGUF` (9B, about 9.5 GB at Q8_0) is the stretch candidate. It
      has not been downloaded.
  - **RSI-Jev v6.0 and decider-2b on the same 382 postings (2026-10-19, `vani bench local
    --endpoint`).** Neither loads in llama.cpp, so each ran behind its own `/v1/systemone`
    server on loopback, measured with the run's exact request. The population is the ledger as
    it stood before 09:00 (`build/rsi-bench-state/`, events before 2026-10-19T09:00), which
    gives the same 382 eligible postings, all `jev` primary, as the d1-3B and d3-mini runs. The
    bench does not print keys, so the identical set is inferred, not checked key by key.

    | model | answered | role_fit | seniority | sponsorship | work_mode | p50 / p95 per posting |
    |---|---|---|---|---|---|---|
    | d3-mini (above) | 382/382 | 77.5% | 79.3% | 88.0% | 57.1% | 3.2 / 4.5 s |
    | d1-3B (above) | 382/382 | 61.8% | 52.9% | 90.6% | 61.0% | 0.74 / 0.96 s |
    | RSI-Jev v6.0-VL 4B, `--effort auto`, fp32 MPS | 192 of 212 tried (partial) | 69.8% | 59.4% | 97.9% | 42.7% | 26.9 / 60.0 s |
    | decider-2b v11, fp16 MPS, `DECIDER_SHARED=0` | 381/382 | 16.5% | 62.5% | 86.4% | 29.4% | 7.8 / 16.3 s |

    Each cell is agreement with d1-ultra; agreement is not accuracy.
    - **decider-2b is broken for this task:** role_fit calls almost everything strong_fit
      (mismatch_domain → strong_fit 106, adjacent → strong_fit 81), and work_mode answers
      not_stated where d1-ultra read onsite (111) or hybrid (95). Its JevArena lead over Lappi
      does not carry over. Report `build/bench-decider-2b.json`.
    - **RSI-Jev is a partial run, on a different subset.** 20 postings passed the bench's 60 s cap,
      then memguard stopped the server (its osascript notice at 11:54:19), so its rows are the 192
      answered among the first 212 postings, not the 382. Its latency is transformers' reference
      DeltaNet path on MPS (fla is CUDA-only), not the model; its card's 23-40 ms is a GB10 with fla.
      It leads on sponsorship and trails on work_mode (hybrid → remote 34, onsite → not_stated 38).
      Report `build/bench-rsi-jev-v6.json`. The same-subset runs of the others were stopped on the
      owner's word (machine under load), so the subset comparison was not made.
    - **decider-ai 1.8.2's shared-prefix path grows memory on MPS:** footprint 6 → 22 GB over about
      110 postings, then an MPS OOM in `shared_prefix.py:205` under
      `PYTORCH_MPS_HIGH_WATERMARK_RATIO=0.4`; uncapped, memguard stopped it at 12:00:17. With
      `DECIDER_SHARED=0` it stayed at 10-20 GB for all 382, at about 7× the latency of the shared
      path (p50 1.1-1.9 s on the postings it reached).
    - The owner chose cloud models for now (2026-10-19). The RSI-Jev venv is
      `research/external/RSI-Jev-v6.0-src/.venv` (gitignored there).
  - The owner decided on 2026-10-18 to port d1 natively to tessl only if it beats Jev. Jev runs
    only with `OPENROUTER_API_KEY` exported, and its `daily_usd` cap is 0.5. (Superseded: the
    cloud model is Liquid d1-ultra, its key also comes from the Keychain, and the live cap is
    $20; see RUNTIME.md.) The promotion table has
    one row per primary backend (d1 vs `jev`, d1 vs `llm`), each needing its own 30 labels. A day
    where the LLM answered after Jev's cap therefore never counts as Jev's baseline.
  - The primary is now `liquid/d1-ultra` (`decide.openrouter_model`, the owner's choice). Since
    2026-10-19 it answers as `d1-ultra` in annotations and eval rows. The 382 earlier rows name it
    `jev`; `vani eval` reads those as `d1-ultra` (primary only, never a shadow), so the numbers do
    not move (`internal/eval/names_test.go`). "Beats Jev" reads as local d1-3B against cloud
    d1-ultra. Lappi-decision's pre-registration amendment 2 records this rename (draft, for the
    owner's review).
  - **Switched to `liquid/d1.2-ultra` (2026-11-17, the owner's call).** It answers as `d1-2-ultra`.
    One probe call resolved it to `liquid/d1.2-ultra-20261116` (provider Liquid, four slots
    answered, $0.00003). Legacy `jev` rows are now pinned to `d1-ultra`
    (`eval.LegacyOpenRouterModel`), not to the configured model, so d1-ultra's readings are never
    credited to d1.2-ultra (`TestLegacyRowsStayD1UltraAfterModelSwitch`). These start again for
    the new name:
    - Drops d1-ultra made are unjudged under the new triage model id. Retriage leaves them dropped
      unless a refresh is asked for (`MaxRefreshUnjudged` 500).
    - The rank-fit `Calibration` has no `d1-2-ultra` entry, so its readings score on raw p until
      `vani rankfit` is re-run.
    - Eval thresholds and Lappi promotion evidence for the primary start from n=0.
    - `vani teacher --of` now defaults to `d1-2-ultra`; pass `--of d1-ultra` for the old set.
  - **Switched to `liquid/d1.3-ultra` (2026-12-01, the owner's call).** It answers as `d1-3-ultra`.
    One synthetic one-slot probe resolved it to `liquid/d1.3-ultra-20261130` (provider Liquid,
    HTTP 200, $0.0000023). Rows written as `d1-2-ultra` keep that name: the backend name comes from
    the model, so nothing is re-credited and no legacy pinning is needed (only pre-2026-10-19 `jev`
    rows are, to `d1-ultra`). As at the d1.2 switch, these start again for the new name: d1.2-ultra's
    drops are unjudged under the new triage model id (dropped unless a refresh is asked for), the
    rank-fit `Calibration` has no `d1-3-ultra` entry (raw p until `vani rankfit`; d1-2-ultra never
    got one either), eval thresholds and Lappi promotion evidence start from n=0, and
    `vani teacher --of` defaults to `d1-3-ultra` (`--of d1-2-ultra` for the old set).
  - **Switched to `google/gemini-decision-2` over OpenRouter (2026-12-16, the owner's call).** It
    answers as `gemini-decision-2`. One synthetic one-slot probe resolved it to
    `google/gemini-decision-2-20261215` (provider Google, HTTP 200, 92 input tokens, $0.0000092;
    same Decisions wire as Liquid). It is not in OpenRouter's public model list. As at each switch,
    these start again for the new name: d1.3-ultra's drops are unjudged under the new triage model
    id, the rank-fit `Calibration` has no `gemini-decision-2` entry (raw p until `vani rankfit`),
    eval thresholds and Lappi promotion evidence start from n=0, and `vani teacher --of` defaults to
    `gemini-decision-2` (`--of d1-3-ultra` for the old set). Open: the OpenRouter provider still
    sends the combined triage prompt as every slot's instructions (`triageInstructions` returns nil
    for OpenRouter, validated on Liquid); the direct Gemini provider sends each slot's own question.
    Whether gemini-decision-2 over OpenRouter does better with per-slot instructions is unmeasured,
    and the 0.9 drop floor was tuned on Liquid's probabilities: read `vani eval` before trusting drops.
  - **The first live runs read nothing (2026-10-18, about 22:10).** `OPENROUTER_API_KEY` was unset,
    so d1-ultra was off. Anthropic refused every call with HTTP 400, "This API key is not scoped to
    a workspace", because `ANTHROPIC_WORKSPACE_ID` was unset; Vani sends `anthropic-workspace-id`
    only when it is (`wire.go`, as Manvi's CLI does). All 300 postings per run stayed Live, and no
    shadow reading was recorded. Since then, the advance phase stops after 20 unread postings in a
    row, or when none of the postings it tried were read, and the run fails. A shell loop then
    stops, and no empty digest is written. Unread postings are summarised in one line, and a
    provider error that differs only in its request id is printed once.
  - `vani label` queues, in order: disagreements, then postings d1 was asked about, then postings
    triaged before the shadow existed. The 604 postings triaged on 2026-10-18 have no d1 reading and
    are not re-asked: `vani retriage` only returns postings that got no reading at all.
  - The qd.sock scoping session recommends about 80 labels: 50 to fit calibration and 30 held out.
    Labelling disagreements first means precision is measured on harder cases than a random sample,
    but the shadow and the primary are scored on the same postings.
  - **Held-out verdict in Vani (2026-10-19, needs the owner's approval before merge).**
    `vani eval --held-out d1-vani-jdtriage-2026-10-18` prints the usual report unchanged, then a
    Promotion table over the pre-registration's held-out postings only. The split ranks every
    labelled key by sha256(salt || 0x00 || key) ascending and holds out the first 30
    (`internal/eval/heldout.go`, `Splits`). It uses the same Promotion arithmetic and the same
    `jev` alias as the all-labels table. Salt and size come from the registered name and are not
    flags. The rule is tested against a digest computed with `shasum`, and the code is tested to
    reproduce the all-labels rows when every posting is held out (`heldout_test.go`). If any label
    line is unreadable, the held-out run refuses, because a missing key could move the split.
    - **Owner decision: what counts as "labelled".** The flag ranks every distinct key in
      `labels.jsonl` (latest line per key). That includes a key whose labels are all `skip` and a
      key with no ledger record. This keeps the split a function of the label file alone. If such a
      key ranks in the first 30, it takes a held-out place but adds nothing to the asked count. The
      registration's rule text does not say whether such keys count. Excluding all-skip keys is a
      one-line filter in `BuildHeldOut`, and it must be decided before any label is read.
    - The flag does not print the labels.jsonl sha256 that the registration's ledger row needs. Run
      `shasum -a 256` on the file at the verdict run.
- **whisper.cpp after the llama.cpp 0.7.0 upgrade:** `whisper-cli --help` runs; no transcription
  was made, because no whisper model is on this Mac.

## Verified (Phase 0)

- **Jobs tab controls reach the model (2026-10-19).** `macos/Tests/VaniApplyUITests` drives the
  real `JobsView` and reads `JobsModel` back. The test bundle re-runs itself as a host process
  (`JobsTabHost`) showing `NavigationStack { JobsView() }` over a fake `vani` with four made-up
  roles; it never starts the app, so no Login Items agent is registered.
  - The driver uses the accessibility API on the host's pid: AXPress on the toolbar Sort and
    Filter menus and their items. Clicks are mouse events the host sends its own window at a
    control's accessibility frame; nothing goes to the window server, so the cursor is not used.
  - The host's app is never activated, so its window is never key; `allowsWindowActivationEvents`
    (macOS 15) lets a first click through. It needs an accessibility-trusted runner, as this Mac's
    is; otherwise, and before macOS 15, the tests skip.
  - The scatter's dots are found from Swift Charts' accessibility bins ("0 to 50", "50 to 100"):
    the bin from 0 gives the plot's edge and width on the square-root age axis, and every other
    bin must agree within 1.5 pt. Gamma and alpha are clicked; a plot read upside down picks delta.
  - On main `fed3ad5` all five pass. Each mutation below fails only its own test:
    - Sort `Picker` bound to `.constant(jobs.sort)`: "the model never reached sort fresh … sort: "default"".
    - Filter fit toggle `set: { _ in }`: "never reached fits [strong_fit] … fits: []".
    - Fit row `.onTapGesture` removed: the click test fails ("fits: []"). The VoiceOver test still passes.
    - Scatter overlay `.onTapGesture` removed: "never reached selection fx:gamma:3 … selection: nil".
    - Fit row `.accessibilityAction` removed: only the VoiceOver test fails ("fits [adjacent]").
  - XCUITest cannot run under SwiftPM ("Device is not configured for UI testing - use of
    XCUIApplication is not supported … in a unit test bundle"). In-process driving still fails as
    before: the process's own accessibility tree is a bare application element, and clicks never
    reach a tap gesture.
  - One run in about 25 once saw the host's accessibility tree empty for 10 s in the Sort test
    (cause unknown). An unreadable children list now prints its AXError in the failure.
- **Lever EU host (2026-10-19).** Vani's real `lever` source and `egress` client
  (`build/phase0-devprism/leverprobe`), free unauthenticated GETs:
  - `quantinuum`, `olx` and `kwalee` (all listed on `jobs.eu.lever.co`) on `api.eu.lever.co`
    returned 121, 55 and 17 postings, all with `jobs.eu.lever.co` posting URLs. On `api.lever.co`
    every one was `board not found`.
  - `spotify` is the reverse: 82 postings on the US host, `board not found` on the EU host.
  - So a board's `region` must match where the company is hosted; the wrong host fails loudly as
    not-found, never empty. Egress's DNS vetting and pinned TLS accept the EU host.
- **DevPrism `--mcp` (2026-10-18, [PHASE0-devprism.md](PHASE0-devprism.md)).** `devprism.binary`
  can be set to `/Applications/DevPrism.app/Contents/MacOS/claude-prism-desktop` with
  `devprism.tools_hash` `1349173b7e4784bf59a8f478d6a4d63fe4f3479e332dba946ad5f09767ecab39`.
  - Every `--mcp` start opens the real `career.db` and runs schema init plus two idempotent
    migrations. On today's db they change nothing: a copy was byte-identical after a session.
  - Only `HOME` selects the data dir.
  - The three tools Vani calls match its shapes on the installed build, and a real `kb sync` against
    a copy added 81 blocks, then reran as 81 unchanged.
  - Ranking input is bounded: every source caps a description at 64 KiB (`srcutil.MaxDescription`;
    ashby, greenhouse, lever, workday, page and its JSON-LD path), far under DevPrism's 1 MiB
    `jd_text` refusal.
  - The installed build (2026-08-22 13:14) is older than the DevPrism checkout. Inferred from
    `git log`: it was built from `24ecbc8` (2026-08-21), the last commit before it. Four later commits
    touch `career_db` or the MCP tools: `777f94b`, `52869d3`, `51b213f`, `90b910c`. Recompute the
    hash after any DevPrism update.
  - **Owner decision before the first real sync: the duplicated work history.** Back up
    `career.db` first. 5 of rkb's 8 `work` blocks duplicate 4 existing DevPrism `experience` blocks
    (same title and org, different ids). Those 4 blocks hold 8 bullets and 4 facts that rkb does
    not carry. Another 5 title matches are at a different org and are not duplicates. The id pairs
    are in `build/phase0-devprism/duplicate-work-blocks.tsv` (gitignored; ids only, plus
    bullet/fact counts). Either delete the 4 old blocks in DevPrism after moving anything worth
    keeping into rkb, or keep both and accept that `resume_gap_analysis` counts evidence from
    either copy.
- **Postings scored while `devprism.binary` was empty (2026-10-19): `vani rescore`.** Those runs
  wrote `scored` with reason "scoring disabled" and no `rank` or `gap.coverage_pct`. Setting the
  binary later did not revisit them, so in the live top 20 of `jobs list --sort priority` every
  posting took the 0.4 coverage prior.
  - What it does: `vani rescore` scores `scored`/`explained` records that have no `rank`, in place.
    The record keeps its status and explanation. It goes through the run's `pipeline.Advance` (`baseAdvancePlan(kindRescore, …)`), so the cap,
    concurrency, cancellation and 20-failure streak are the run's. It calls DevPrism only, never a
    model. `--dry-run` reads a snapshot without the lock. See [`RUNTIME.md`](RUNTIME.md).
  - Why a missing `rank` stands in for the reason: the folded record keeps no event reasons. Every
    real score writes `rank`, and a copy of the live ledger showed the two agree.
  - Dry run on a copy of the live ledger, taken 2026-10-19: **1,631 would be rescored** (1,581
    explained, 50 scored), 0 without a description, and 51 digested left alone. The live `.state`
    was not written.
  - **Owner decisions:**
    - Run `vani rescore` against `.state`. Stop the daemon first, since the command needs the
      ledger lock.
    - Whether the 51 digested postings should be scored too. They would keep `digested`.
    - Whether to re-pick the 1,581 kept explanations. They were picked without the coverage, and
      re-picking costs an OpenRouter call each.
    - Whether the daily run should also do this. That would be one `pipeline.Advance` call with `AdvancePlan.Select = rescorable`
      call in `runOnce` after the advance phase. It was left out: it would compete with the live
      backlog (1,186 `live` that day) for `advance_per_run`. The class only arises from an empty
      binary; a DevPrism that is down leaves postings `triaged` and the run retries them.
- **Decisions API, four slots in one request (2026-10-19 02:18 UTC, `liquid/d1-ultra`).** The owner
  approved one paid call, sent by `build/phase0-devprism/jevone`: Vani's real `jdtriage.Question` for a
  synthetic posting, `decide/jev` with `MaxAttempts: 1`, through `egress`.
  - Result: 1 HTTP request, status 200, 755 ms. All four slots answered (`role_fit`, `seniority`,
    `sponsorship`, `work_mode`), each `{"type": "choice", "choice", "probabilities", "confidence"}`.
    `state: {"text": ...}` was accepted. The response names the resolved model
    (`liquid/d1-ultra-20261015`) and `"provider": "Liquid"`.
  - **`usage.cost` is USD**: `{"input_tokens": 664, "output_tokens": 0, "cost": 0.000027888}`, which
    is exactly 664 tokens at the published $0.042 per million input tokens. `decide/jev` charged that
    value as `cost_usd`.
  - Readings: senior, sponsors_visa and remote, each correct for the posting. `role_fit` was
    `mismatch_seniority` (0.93), correct against the default early-career target.
  - `decide/jev` records `confidence` (for example 0.913) as the slot probability, not the chosen
    option's entry in `probabilities` (0.931). That is by design: it prefers `confidence` and falls
    back to `probabilities[choice]` (`decide/jev/jev.go:454-456`), as the email engine does.
  - Set as Vani's decision model on 2026-10-19: `.state/config.json` `decide.jev_model` is now
    `liquid/d1-ultra` (was `typesafe/jev-1.13`). `vani config check` passes. Key env
    `OPENROUTER_API_KEY`; cap `decide.daily_usd.jev` 0.5, about 17,900 postings a day at this call's
    cost.
- **Local d1-3B (Q8_0) on llama.cpp 0.7.0 (2026-10-18).** llama.cpp 0.6.0 refuses the model
  (`unsupported decision model type: lfm2-d1`). The model is at
  `~/Code/research/models/LiquidAI-d1-3B-GGUF/`, sha256 `2f0942d5…eaba77d`.
  - `localserver` starts it in about 2 s and stops it cleanly. A real `vani run-once`, run without
    keys, started and stopped it before failing at "no decision backend". No process was left behind.
  - The check used three synthetic postings and 12 slots, through `decide/jev` (`Name: local`) over
    `egress.Loopback`, with the configured target summary rendered as in a real run.
    - The `combined` question scored 10/12, at about 0.3 s per posting on Metal.
    - Both misses had low probability: a `role_fit` at p 0.22, and a `seniority` at p 0.37 on a mid
      sales role.
    - Without the target summary, `per_slot` scored 9/12 and `combined` 10/12.
  - **CPU (`-ngl 0`) and Metal gave the same choice on all 12 slots.** Probabilities differed by at
    most 0.03, and CPU took about 4 s per posting.
  - A low-probability answer is still read as `answered` (the Jev wire shape has no abstain). Only a
    drop rule's `min_openrouter_prob` turns probability into action, and only for the configured
    OpenRouter model's name (`DropPolicy.calibrated`, `internal/pipeline/runner.go`); `local` is
    only ever the shadow and never drops.
  - **Prompt variant measured:** each option goes out with its fixture description
    (`jdtriage.Descriptions()`), and the target summary is in the state. The options are in
    alphabetical order, not fixture order: `decide/jev` builds `criteria` as a Go map and encodes
    it with sorted keys (`decide/jev/jev.go`, `body`; `jsonwire.V1Bytes`). Cloud and local get the same order,
    so the comparison stays fair. The
    qd.sock scoping session found that the bare option strings change 3 of 12 choices and that a
    reordering can move a probability by up to 0.36. A shadow verdict therefore holds only for this
    variant; an adapter that serves d1 has to send the same descriptions in the same order.
  - **Metal only.** `localserver` passes `--device MTL0 -ngl all`, following the owner's rule
    (2026-10-18) that on-device decider runtimes use Metal by default and never fall back to CPU.
    Measured: an absent device makes llama-server exit 1 at startup ("invalid device: MTL9"), so
    without Metal the run carries on without the shadow. The test fake reports unhealthy unless it
    was started Metal-only. A real start took 3.0 s and gave the same 10/12.
  - **What the verdict covers.** The served runtime for d1 is to be a native tessl/qd-metal port
    (Lappi-decision `docs/third-party-decider-runtime-2026-10-18.md` §10/§13), not llama.cpp.
    llama.cpp is the eval path and the port's parity oracle on the same GGUF weights. So a
    promotable verdict from `vani eval` holds for the port only once the port passes parity with
    llama.cpp on the same prompt variant.
  - **Slots and context:** `localserver` leaves `-np` on auto. On 0.7.0 that gives
    `n_slots = 4, n_ctx_slot = 8192, kv_unified = true`, so the four combined questions run in one
    pass over a shared 8192-token pool. A maximum-size posting (past the 24 KiB cap, with the
    summary) answered in 2.1 s without a context error. Do not add `-np 4` alone. Measured with
    `-c 8192 -np 4`, the log shows `n_ctx_slot = 2048, kv_unified = 'false'`, and the same posting
    (5073 tokens) was refused with HTTP 400 ("exceeds the available context size (2048 tokens)").

## Known limits

- **Absence ages every open posting, digested ones included (2026-10-19).** `Reconcile`
  (`internal/pipeline/reconcile.go`) counts a miss for every posting on the board that is not
  dead, duplicate or dropped. Two misses in a row kill it. When the same content is listed again,
  the posting goes back to the status it died in (`died_from`), so a digested posting is not
  triaged or sent in a digest a second time. Dead records written before `died_from` existed come
  back as live. Absence is only as good as the listing:
  - By the `sources.Source` contract, an empty listing means the board has no postings, so every
    posting on it dies after two runs. Each adapter must therefore fail on a response it cannot
    read, never return an empty list for one. Greenhouse, Lever, Ashby, Amazon, Apple, Google,
    Eightfold and page boards already did. Workday now fails on a reply with no `jobPostings`
    array.
  - Workday stops at the first empty page even when the first page's `total` promised more
    (`TestEmptyPageStopsLoopWhenTotalOverstates`). If the service returns an empty page part-way
    through by mistake, the postings it did not reach count as missed. This was an earlier choice,
    kept because a live `total` that overstates would otherwise fail the board on every run.
    Since 2026-11-12 the gap is counted instead of passing silently: `workday.Stats.Short` (per
    query, summed) reaches the run record as `boards.short` and `items[].short`, and `vani runs
    show` prints a "Listed short" line per board. It is still not a failure. The same count covers
    a split query's allowance (a bucket whose own total dropped with its rows) and the
    `max(1, count/100)` that SmartRecruiters, Oracle HCM and IBM tolerate. Apple's tolerance is
    left uncounted: per its code comment it absorbs repeats Apple itself counts in the total, not
    missing jobs (read from the comment, not re-checked live).
  - **Open:** page boards (`internal/sources/page/page.go`) read one page and do not follow
    pagination, so a careers page with more jobs than its first page lists them partially and says
    nothing. Following a pager means following links from page content, which the rules forbid for
    untrusted text; it needs a design (an owner-declared next-page pattern, say), not a patch.
  - Jibe (`jb`, AMD) fails the board when a page adds nothing before `totalCount` is reached,
    as Eightfold does. Live on 2026-10-19 the unsearched AMD listing read 1278 of 1278 in 13
    pages, so an overstated total has not been seen.
  - **Residual (audit A2-4, 2026-10-20; floor DECLINED 2026-10-21, decision delegated to Fable):** a
    well-formed empty listing during an ATS outage still ages the board. It is treated as aged,
    not suspect, and there is no floor ("never age a board to zero in one run"). Unreadable replies are
    already refused by each adapter (above); `Dead` needs `MissesToDead` (2) consecutive misses
    (`internal/pipeline/reconcile.go:31`, applied at `:258-264`); `died_from` restores the posting when
    its content is listed again (`reconcile.go:191-195`); and a floor would hide a board that was
    genuinely emptied. Revisit if an adapter is seen returning a well-formed empty list while the
    service is down. **Superseded 2026-11-12:** an empty or mass-short listing now holds its absent
    postings 14 days from their own first miss (docs/RUNTIME.md "When a posting dies"). Also recorded in "Audit 2026-10-19: criteria not built as written".

- **Jibe remote and pay rules are read from one tenant (2026-10-20).** The AMD payload has no
  remote field and no populated `salary_*_value`. `internal/sources/jibe` now marks a posting
  remote when `location_name`'s last segment is `Home Office` or `Home Office_…` (33 of 1286
  live rows), and leads its description with a pay line from `tags2`/`tags3` (1283 of 1286 rows,
  all `"USD $178,500.00/Yr."`-shaped). Both are AMD's conventions; `tags2`/`tags3` are custom
  tags another Jibe tenant may use for something else. The pay parse only accepts that exact
  money shape in one currency, so a different use leaves no pay line rather than a wrong one.
  Not read yet: `employment_type` (29 `TEMPORARY`, 6 `PART_TIME`) and `tags1` (Yes/No, meaning
  unknown).
  - A second tenant, PepsiCo (`www.pepsicojobs.com`, 431 rows of one search), confirms neither
    rule misfires: its `tags2` is a date and `tags3` a job family (0 pay lines; its pay is in
    the description, which `ParsePay` reads), and its `location_name` is dash-separated
    (`Neu-Isenburg Home Office-DEU`), so its home-office roles are missed, never mis-flagged.
    Its rows have no `client_code`, and 190 of 431 ids are Paradox ids (`P1-6635769-1`), which
    the digits-only id check refused, failing the whole board; ids are now any
    `[A-Za-z0-9_-]` segment up to 64 characters, de-duplicated case-insensitively as keys are.
    Its `tags1` holds recruiter names: personal data, never to be read.
  - Jibe client-canonical URL handling (2026-10-28; commit 5351d15). GitHub's rows named `{client}.jibeapply.com` as `canonical_url` while `www.github.careers` served each job, causing rows to fail shape validation. `internal/sources/jibe` now accepts the board's own client code on `{client}.jibeapply.com` as canonical while preserving the configured board host on the stored posting.

- **Live audit of the search-site sources (2026-10-20).** Fixed on branch `sources-live-audit`:
  - Workday: `jobPostingInfo.additionalLocations` was not read, so multi-location postings
    (9 of 20 NVIDIA, 7 of 20 Intel listing rows) kept their primary place only, and NVIDIA
    JR2021784's only remote place (`US, CA, Remote`) was lost; neither tenant sends
    `remoteType`. `Location` now joins them (at most 20). `timeType` now leads as a role
    line (below). Unread: the `workerSubType` listing facet (fixed-term intern/contract).
  - Apple: a multi-location posting has one Pay & Benefits footer per location with different
    ranges (200688031: $175,000–$308,500 San Diego/Seattle, $184,700–$324,800 Cupertino), and
    the adapter read the first footer only. It now leads with a pay line holding the envelope
    of the US footers' base-pay sentences (the body is unchanged). Metro locations with no
    city (`San Francisco Bay Area`) keep their name. Unread: `jobsData.type`, `PIPE` on 12 of
    15 live details including recent ones; "evergreen pipeline" is an inferred meaning, so it
    is not put in front of the decision model.
  - Eightfold: Microsoft marks remote roles only in `efcustomTextWorkSite`
    (`0 days / week in-office – remote`) while `workLocationOption` says `onsite`; both are
    now read. Qualcomm's `locationFlexibility` (`flexible_within_country`) is unread, meaning
    unverified. Qualcomm's search answered 429 with no `Retry-After` on 4 of 6 requests after
    an unspaced burst; Eightfold is now paced (below), at a spacing that is a guess because
    the tolerated rate was never measured. Eightfold's and Apple's own `MaxPostings` are 200
    (Amazon 500, Google 20 per term; `srcutil.MaxPostings` 5000 is only the shared default),
    so broad searches (Microsoft "machine learning" 338, Qualcomm 365, Apple "LLM" 362) fail
    those boards by design and need a narrower search or location filter.
  - Google: a remote role names only states in its locations; field 18 opens with
    `Remote location(s):` (3 of 3 `has_remote=true` results, 0 of 92 others) and now sets
    `Remote`. `has_remote` is not a board filter key (a contract change); fields 20 (1–4,
    likely level) and 11 are unread.
  - `jobinsight.ParsePay`: (1) a not-pay word in a finished sentence before a range no longer
    vetoes it. Every Google posting's "…relevant education or training.\nUS: $188000 -
    $274000 (USD)" read as no pay (0 of 16; 95 of 95 after); a pay word there still names a
    lone amount. (2) A code before a symbol (`CAD $114,400 - CAD $203,900`, Microsoft
    Montreal) read as USD; the code now wins. (3) Every reader of a posting's pay (digest,
    `vani jobs`) goes through `jobinsight.PostingPay`, which gives a bare `$` the currency of
    the posting's places when they all name one dollar country (Canada, Australia, New
    Zealand, Singapore); an explicit code still wins. A province alone ("Markham, ON") or a
    mixed remote scope stays USD. (4) TWD, MYR, CNY, KRW, RON, RSD and SAR are read: AMD's
    1242 pay lines went from 1068 read to 1241. The Armenian dram is left out (its code is
    AMD's name). The Mac app's currency picker is pinned to `PayCurrencies` by
    `TestSwiftPayCurrenciesMatch`.
  - Amazon: no change. Pay is in `preferred_qualifications` text and `ParsePay` read 338 of
    338; `is_intern`, `is_manager` and `university_job` were null in all 768 rows, so the
    description's role flags never fire. `optional_search_labels`' `amazon-cleared-jobs`
    (14 of 768) now leads as "security clearance" in the role line.
  - Shared source plumbing: `srcutil.Pacer` spaces one board's requests within a total wait
    budget (Jibe 5 s / 15 min from AMD's Crawl-delay; Eightfold 2 s / 15 min). `GetJSON`
    retried a 429/503 without `Retry-After` after 5 s, 15 s and 30 s, then failed the board.
    (Superseded on 2026-10-23 when this work was merged onto main: main's jittered exponential
    backoff with per-request, per-board and per-run retry budgets, its `rate_limited` board
    outcome and the host throttle won, and that fixed schedule was dropped. The `Pacer` stays:
    it spaces a board's own requests and sits above egress's one-second per-host floor, which
    a paced wait already spans, so the two never add.) Adapters' structured role facts lead as one `srcutil.RoleLine` in one employment-type
    wording (Jibe `employment_type`, Workday `timeType`, Eightfold role/employment/work site,
    Amazon schedule and clearance), stripped by `SourceText` like pay lines, so a board
    changing only a role field re-renders a stored posting rather than re-triaging it (the
    one-time move of Eightfold's and Amazon's old lead lines cost nothing: the ledger was
    empty). Every API adapter's title goes through `srcutil.Title` (entities, whitespace,
    300-byte cap).
  - Stored postings: reconcile now refreshes a stored posting whose listing changed only in
    location, remote flag, department, URL, apply URL or company (event reason `refreshed`;
    status and annotations kept). An empty listed field never blanks a stored one, and a
    partial (extension) listing may set the remote flag but never clear it. A title-only
    change is still `Unchanged`: triage, the title drop rules and fallback keys read titles,
    so refreshing one under a standing triage would be wrong, and re-triaging title edits is
    a spending decision left open. The same rules now govern the re-rendered, reappeared and
    re-dated paths, which before stored the listing wholesale (blanking stored fields and
    moving a stored posted date). The run record's per-board counts now carry `refreshed`,
    `kept`, `redated` and `revived`.

- **~~A run without a decision backend lists its boards (2026-10-20).~~ Not kept (2026-10-23).**
  Main's later design won on the merge: `--list-only` needs no backend and succeeds, and a run
  that advances is refused before it folds the spool or lists any board
  (`TestFullRunWithoutBackendStillRefusedAfterListOnly`, `TestRunOnceCLIListOnlyWithoutBackend`).
  The advance stop `no_backend` and its notice were removed. Reverting that is the owner's call;
  the snapshot commit holds the old code. What it said: before, `run-once` and the
  daemon failed before reading any board when no backend could be built (no API key), which
  left the Jobs list empty. Now they list the boards and run the engine's own stages (drop
  rules, near-duplicates), record the postings live, then fail with advance stop
  `no_backend`, so the run never records as finished; `--list-only` passes. The app's notice
  says the postings are in Jobs. The inbox poll (advance only) still refuses without a
  backend.
- **The CLI's default config and state are not the app's (2026-10-20).** The app runs `vani`
  on `.state/config.json` and `.state/state` (its `draft-settings.json`); a `vani` started
  without `VANI_CONFIG`/`VANI_STATE_DIR` uses `~/Library/Application Support`, a near-default
  pair nothing reads. Resolved the same day: `vani` now refuses to run when the app's settings
  name another pair than the one it defaulted to, and `vani status` says where each path came
  from; every `vani` reads the OpenRouter key from the Keychain item `openrouter-api-key` when
  the variable is unset (`VANI_NO_KEYCHAIN=1` opts out). The owner moved `.state/` to the
  default location the same day, so the app and a bare `vani` now share one pair. Still open:
  Claude keys for scheduled runs, signing `vani`
  so the Keychain grant survives rebuilds, and installing a daemon (the schedule never fires
  without one; since 2026-10-23 the app's Run on schedule can keep it, below). `docs/RUNTIME.md`
  maps every entry point to its config, state and keys.
  - **Merged with main's schedule agent (2026-10-23).** `vani`'s own Keychain read and the app's
    schedule agent read the same item, so they were made one policy: the environment wins; a
    `vani` the app starts with the decision key gets `VANI_NO_KEYCHAIN=1` (the app is the one
    reader for it, and a refused or unanswered read is not asked again by another binary); a
    `vani daemon` started any other way (the plist) reads the item itself once, at its start,
    bounded to 60 s, and announces the result in `daemon.json` (`source: "keychain"`, or the
    reason there is no key in `reason` and `keychain`). The schedule hint and `vani status`
    say this. Not run against the real Keychain: the tests replace the read.
- **`cmd/vani/jobscmd.go:102` still names `jobinsight.ParsePay`** in a comment; it reads
  `PostingPay` now. Left because that file was mid-edit in another session.

- **Workday serves at most 2000 rows of one query, then page 1 again (seen live, NVIDIA,
  2026-10-19).** `nvidia/NVIDIAExternalCareerSite` answers `total: 2000` while its facets count
  2753 (`timeType` and `workerSubType` agree). Offsets 1980 and 1990 return the last rows; every
  offset from 2000 to 6000 returns page 1 again (`JR2026658` first) with HTTP 200. Before the merge
  `2841b02` the Go adapter was safe only because `offset >= total` stopped it at the capped total,
  and its `MaxPostings = 200` made NVIDIA fail as `ErrTooManyPostings` on every run. Inside a
  facet-filtered query, the applied
  facet's own counts span the whole board (its other options), so they never size that query.
  - **The extension's crawl handles it** (`extension/src/crawler.ts`): it pages to the window,
    detects the wrap, and splits a larger board by a facet whose buckets sum to the board's count.
    Live: 2753 of 2753 listed in 16 queries and 150 requests, about 80 s.
  - **Save is now refused, listing is still open:** `vani jobs ingest` with `save_search` no longer
    saves a Workday search the adapter cannot list. `saveSearch` (`cmd/vani/jobsingest.go`) calls
    `workday.CheckSize`, one limit-1 request per search term, and answers status `invalid` when a
    term is over `MaxPostings`, or when the check could not run. The jobs are still queued. This
    adds no field to the ingest JSON. It checks each term alone, not their union, so a board of
    several small terms can still fail in `List`. `vani watchlist add --ats wd` has no such check.
    The saved board carries only `q`: URL facets are not applied by the adapter, so the reason says
    to narrow by search terms.
  - **Go side, merged (`2841b02`, `internal/sources/workday/crawl.go`):** the adapter pages to the
    window, fails on a wrap or a repeated page, and splits a bigger board by a facet. A board's
    listing limit is `max_postings`, defaulting to `workday.MaxPostings` (5,000), with a ceiling of
    `sources.MaxPostingsCeiling` (10,000). It makes at most 300 detail requests per board per run.
    Stored postings are reused, and new ones the title rule drops are not fetched. Tested on a fake
    NVIDIA-shaped board only; **not yet run live from the daemon.** The installed app's bundled
    `vani` predates it.
  - **Fixed 2026-10-22, wrap at the total:** `salesforce/External_Career_Site` "machine learning"
    counts 40 on its first page and 0 on every later one, and answers offset 40 with page 1 again.
    The walk paged until a short page, so a total that is a multiple of 20 sent it to offset 40 and
    refused a complete listing. It now treats the wrap as the end once every job the first page
    counts has been read (when the total is a positive integer under the window and at least the
    page's rows). It still asks for the page past the total, one extra request, so a first total
    that understates the board cannot cut the listing short and age unread postings. A wrap
    before the total still fails the board, and so does a wrap with no usable total. A later
    page's total is ignored. A board that shrinks onto a full page mid-walk fails that run.
  - **Open, ingest bound:** a crawled job's description reaches Vani only as the 4000-byte
    `snippet` (`docs/EXTENSION_INGEST.md`). The crawl sends the part that describes the role, not
    the company boilerplate, but triage and scoring see that excerpt, not the whole posting.
  - **Run as a loaded extension (2026-10-19, headed Chrome, throwaway profile):**
    - **Worked:** the drawer's "Crawl all pages → Vani", progress, Stop, NVIDIA (135 jobs, all
      descriptions) and a Greenhouse pager (14 pages, 667 jobs) all worked through the native host.
    - **Refused:** the installed app's bundled `vani` (built 20:38) has no `jobs ingest`, so it
      refused every batch. A `vani` built from this tree queued the same 135-job batch.
    - **Not tried:** saving a daily search.
  - **Saving from the extension:** a Workday board over 5,000 jobs (`crawlrun.ts`
    `DAEMON_WORKDAY_MAX`, matching `workday.MaxPostings`) is not saved as a daily search. A board
    saved from the extension has no `max_postings` of its own.

- **Salesforce is left off the watchlist (owner's call via Fable, D15, 2026-10-19).** Its
  Workday board is `salesforce/External_Career_Site` on `salesforce.wd12.myworkdayjobs.com`.
  Search totals from one limit-1 cxs search per term, through Vani's egress on 2026-10-19:
  "early career" 148, "LLM" 236, "AI engineer" 886, "Agentforce" 1,557. "early career" is the only
  term seen under the 200-posting cap. "LLM inference", "machine learning engineer" and "new grad"
  got HTTP 429 at Vani's 1 s per-host pace and again 8 s apart, so their totals are unknown. A
  148-posting board needs one detail GET per posting on top of the search pages, so at that rate a
  run would most likely stop on 429 part-way (`srcutil` gives up after 3 attempts) and leave the
  board unchanged. To revisit: probe again from a quieter moment or IP, and add the board with
  `--search "early career"` only if a whole listing completes.

- **Pay is read from text, by fixed rules (`internal/jobinsight/pay.go`).** Display and browse
  filters only; no engine rule reads it.
  - Lever and Ashby now carry their pay into the description (owner's call, 2026-10-19). That
    changed every Lever and Ashby posting's description hash. On the first run after it,
    `Reconcile` (`internal/pipeline/reconcile.go`, the `DescriptionHash() != hash` case) marks each
    one Live with reason `changed` and clears its triage, score, rank and explanation. Each is then
    re-triaged, re-scored and re-explained (decision and LLM spend, under the daily caps), and every
    one not hidden in Jobs is listed in the next digest again. Marks and notes are kept (they live
    in `internal/marks`). A posting dropped before is re-triaged too, and may come back.
  - Greenhouse's job-board API returns structured pay (`pay_input_ranges`) only from the
    single-job endpoint with `pay_transparency=true`, not from the list Vani reads
    (docs.greenhouse.io/job-board.html, checked 2026-10-19). Fetching it would be one request per
    posting, so Greenhouse pay is whatever the posting's own text says. Workday and page boards are
    the same.
  - A bare "$" reads as USD. A Canadian or Australian posting that writes "$" without "CAD"/"AUD"
    near the amount is read as USD and compared as USD.
  - No exchange rates: `--min-salary` leaves out a job that states pay only in another currency.
  - Several ranges in one currency (location bands) become one envelope, so `--min-salary` keeps a
    role if any band reaches the floor. A range that would stretch the envelope past 3× (an intern
    band, a variable-pay range) is left out and the earlier ranges stand.
  - Bounds: 128 KiB of text, 8 KiB of text around currency signs, 4,000 amounts. Measured on this
    Mac (`BenchmarkParsePay`, min of 3): about 0.12 ms for a 64 KiB posting with one range, and
    about 2.5 ms for 64 KiB dense with currency signs (the window cap's worst case).

- **llama-server on a Unix socket leaves the socket file behind** (llama.cpp 0.7.0, `--host
  <path>.sock`). It does so even after a clean SIGTERM (exit 0), and the next start on that path
  fails with `couldn't bind HTTP server socket`. Vani's `localserver` uses a TCP loopback port, so it
  is unaffected. Any socket adapter (the Lappi-decision qd.sock plan) has to remove a stale socket
  itself after checking that nothing is listening. Serving over the socket works: health, then
  `/v1/systemone`. The socket was created `srwxr-xr-x` under the default umask. On macOS, connecting
  needs write permission, so only the owner should be able to connect. That is inferred, not tested
  as another user; keep the socket in a 0700 directory anyway.

- **Lightpanda proxy token is in argv.** The per-run token rides in `--http-proxy` and
  `--proxy-bearer-token`, so another process of the same user can read it with `ps` while a
  board's browser runs. Bounded: the proxy listens on loopback only, the token is fresh per run and
  dies with the proxy, and it only forwards to allowlisted hosts on 443. `lightpanda help` lists
  proxy credentials as flags only (`--http-proxy`, `--proxy-bearer-token`; checked 2026-10-18).
- **One `lightpanda mcp` process per board** (since 2026-10-19; was one `lightpanda fetch` per
  page). `page.MCPBrowser` drives it over stdio JSON-RPC (`goto`, then `html`); its RobotStore is
  shared by the board's pages, so a board asks its host for robots.txt twice per run (Vani's
  Crawl-delay read, once per run, and lightpanda's, once per board) instead of N+2. Measured on
  1.1.0-nightly.10455; the proposal, with the failure-mode table and the `serve`/batched-`fetch`
  alternatives, is `long-lived-lightpanda-proposal.md` in the side-session notes of 2026-10-19.
  What remains:
  - A hung page cannot be abandoned inside lightpanda (it ignores `notifications/cancelled` and
    answers one request at a time), so a load that outlives `lightpandaTimeout` kills the process;
    the next load starts another, which reads robots.txt again. At most 3 restarts per board.
  - Within a board the process keeps cookies between pages (each `fetch` started cookie-less).
    Nothing crosses boards: the board's end resets the process.
  - The page proxy's tunnel lifetime is `page.BoardTimeout`, since one CONNECT now serves a whole
    board. Its per-tunnel byte cap (64 MiB each way) can still be reached by a board with many large
    pages; lightpanda then re-sends the request in flight on a new tunnel, unpaced (measured for a
    tunnel cut mid-request). Raise `MaxBytes` for the page proxy if a live board hits it.
  - Not measured: memory over a 52-page board in one process; redirects (whether robots.txt is
    checked per hop); a tunnel cut while a large body is streaming.
- **Lightpanda has no `structured_data` dump mode;** JSON-LD is parsed from the `html` tool's
  document (the mcp `structuredData` tool exists but is unused). Telemetry is on by default and is
  disabled through `LIGHTPANDA_DISABLE_TELEMETRY=1`.
- **`kb sync --confirm`: built 2026-10-19 on the owner's "Build confirm flow" (audit card 12),
  tested on fakes only, not run against DevPrism.** Without the flag nothing changed: an overwrite
  DevPrism asks about is reported as `needs_confirmation` and skipped. With it, each block DevPrism
  answers `inputRequired` for in that run, and only such a block, has its loss read from
  DevPrism's `requestState` (the dropped bullet and fact ids and the rewritten locked bullets,
  `tools_career.rs:945-952`), printed with the old text, and is confirmed by resending the same
  block bytes with that `requestState` and `{confirm:true}` (`internal/kbsync/confirm.go`).
  `--dry-run --confirm` is refused. The flag is the consent; there is no per-block prompt.
  - The confirmation has to happen in the same run: DevPrism keeps the token in its process's
    memory for 5 minutes, single use, bound to `blockId:sha1(block)` (`elicitation.rs:39`,
    `145-166`; `tools_career.rs:144-148`).
  - DevPrism does not bind the token to the block it replaces (`tools_career.rs:879-911`), so a
    block edited in DevPrism after the run read it would lose the edit unseen. Vani re-reads the
    block just before confirming and reports `stale` if it changed. A window remains between that
    re-read and DevPrism's write. Closing it is a DevPrism change: put a digest of the prior block in
    the subject. Not done; DevPrism was read, not changed.
  - A `requestState` Vani cannot read (not base64 or JSON, a list missing, nothing named, over
    64 KiB) is not confirmed: what would be lost could not be shown.
  - A refusal (`-32002`, e.g. DevPrism restarted between the two calls) is reported as
    `confirm_rejected` and the sync goes on; DevPrism down or timing out stops it with the error.
  - The fakes mirror DevPrism's checks from its source; the wire shape (`requestState` field names,
    base64 of JSON) has not been checked against a running DevPrism.
  - Tests: `internal/kbsync/confirm_test.go`, `cmd/vani/kb_test.go` (`TestKBSync*Confirm*`).
- **kbsync shared bullets: fixed in code, not yet run against the real career.db.** 14 rkb
  bullets are listed by more than one entry. Before the fix, every copy kept the bare rkb bullet
  id. DevPrism keys embeddings by `(owner_id, model)` with the bullet id as `owner_id`, so the
  copies shared one embedding row. A search hit then resolved to an arbitrary parent block
  (`career_db/vectors.rs:629-635`, `LIMIT 1`). Deleting one parent also dropped the embedding the
  other still used (`career_db/mod.rs:526-556`).

  Now every bullet id, shared or not, is `<entry id>/<bullet id>` (`scopedBulletID` in
  `internal/kbsync/blocks.go`).
  - Why every bullet: an id does not change when a second entry starts listing a bullet.
  - Why `/`: it is outside rkb's id alphabet `[A-Za-z0-9._:-]`, so a scoped id never collides
    with a bare id.
  - DevPrism accepts it: `Bullet.id` is an unvalidated `String` (`career_db/mod.rs:49-60`).
    `career_upsert_block` caps only the whole block, at 1 MiB, and every DevPrism lookup compares
    the whole id.
  - Refused: an entry with an empty id, or any id containing `/`, is blocked, never sent.
  - Hashes: `hashVersion` is now 2, so every hash changed. State written before the fix reads as
    "update", never "unchanged".

  **Limit left: a block already synced with bare ids.**
  - `buildUpdate` renames each bare-id bullet to its scoped id. That keeps DevPrism's fields on the
    bullet and does not duplicate its text.
  - DevPrism's overwrite gate counts the vanished bare id as a dropped bullet. It answers
    `inputRequired`, which `kb sync` reports as `needs_confirmation`.
  - A plain sync never confirms. It records no hash, and it asks again on every run.
  - Ways out: `vani kb sync --confirm` prints the dropped bare ids and confirms the rename (see
    "kb sync --confirm" below), or the owner deletes that block in DevPrism and the next sync adds
    it fresh with scoped ids, because `Plan` adds any block DevPrism lacks.
  - No real sync has run, so only the Phase 0 copy of career.db has bare ids.
  - Tests: `internal/kbsync/scoped_test.go`.
- **`kb sync` sends the approved pool only, and `--replace` retires the old blocks (built 2026-10-23;
  fakes and a copy only, the real sync is the lead's step).** Two problems with the first design:
  it sent every bank entry (superseded wordings, unreviewed drafts, 11 CAUTION claims in synced
  bullets), and it never deleted, so DevPrism's 43 blocks from the 2026-08-22 markdown import
  (LiquiTask "Deprecated", WisDev, Chronicle, filler) kept feeding `resume_gap_analysis`, which
  Vani ranks postings with. Now:
  - `kbsync.ResolvePool` (`internal/kbsync/pool.go`) cuts the bank to `kbsync.Eligible`'s verdict
    over `kb.selections` (`eligible.go` owns the rule). An entry no selection lists is not synced;
    a listed entry with no eligible bullet is withheld with a reason; a listed degree with no
    bullets syncs as a bullet-less block. `kb.selections` empty refuses the run. The block hash
    covers the bullet list, so a block whose bullets all pass hashes as before (no `hashVersion`
    bump, no re-send); one that loses a bullet updates, and `buildUpdate` now drops an rkb bullet
    (id under the block's `entry/` prefix) that rkb no longer lists, which DevPrism gates behind a
    confirmation. DevPrism's own bullets stay. `Plan.Cautioned` is computed over what is sent and is
    empty for a pool.
  - `--replace` (`internal/kbsync/replace.go`, `backup.go`, `cmd/vani/kbcmd.go`): orphans are the
    DevPrism blocks the pool does not produce. Only kinds the sync writes (`experience`, `work`,
    `project`, `education`) are deleted; the 2 `publication` blocks have no rkb source to re-add them
    and are spared unless `--delete-all-kinds` (or named with `--keep`). Order: copy `career.db`,
    start DevPrism, check the copy holds exactly the ids DevPrism lists, upsert the pool, delete
    only if every pool block landed (`Result.Landed`), then `career_delete_block` per orphan through
    the same confirmation round trip as upserts (`confirm.go`, now shared); stops at the first
    DevPrism error; a block already gone is not an error; a block changed since the plan is `stale`
    and kept. Guards: at most `--max-delete` (default 100, ceiling 500), and nothing is deleted when
    the pool has no block to sync.
  - **Backup is Vani's.** DevPrism writes no `career-db-backups/`: `rg -uu "career-db-backups"` over
    the DevPrism checkout finds nothing (the only backup code is `plugins/path_guard.rs` for project
    files), and `career_delete_block` removes the row and embeddings with nothing kept
    (`tools_career.rs:1044-1060`). The five files there are not from DevPrism's code. `sqlite3
    .backup` takes a consistent snapshot of a WAL database with a writer present
    (`TestBackupIncludesUncheckpointedWAL`); the copy is read back (`quick_check` ok, ids listed).
    Needs a `sqlite3` binary (macOS ships `/usr/bin/sqlite3`).
  - Not changed, worth knowing: Vani sends `kind:"work"` (`blocks.go:44`); DevPrism's canonical kind
    is `experience` (`src/lib/resume-sections.ts`). Ranking normalizes it (`career_match/selection.rs:93`),
    the UI's kind list may not.
  - Tests: `internal/kbsync/{pool,replace,backup}_test.go`, `cmd/vani/{kbpool,kbreplace}_test.go`.
- **kbsync tagging: built, smoke-tested on a copy, real sync still held by the owner.** DevPrism
  scores synced blocks without embeddings (skills, persona, recency, seniority), so rkb blocks were
  never picked. `hashVersion` 3 now sends skills from the stack, persona `ai`, plain titles/orgs and
  ISO dates, skips rkb variants, and unions skills/personas on update (`internal/kbsync/tags.go`,
  `markdown.go`). On a copy of career.db, Build picked rkb blocks for all three smoke postings, and
  no `](`, `*` or `[` reached the PDFs. Open, the owner's call:
  - **Duplicates now print.** DevPrism's own 43 blocks and rkb's copies of the same work both get
    picked: M.S. Biomedical printed twice (`edu_8eb29acf142a` and `master-of-science-in`), and
    Research Tools still leads with the deprecated LiquiTask (`pro_154b7ff50102`). rkb also has two
    entries for one project (`agent-evaluation-harness-manvi`, `agent-harness-evaluation`), not
    linked by `origin`, so the variant rule does not catch them. Ways out: retire the old DevPrism
    blocks rkb now covers, and merge the two rkb entries.
  - Work entries have no `stack`, so rkb work blocks carry no skills.
  - Bullets: ResolveText strips `**bold**` (as rkb's text renderer does), though DevPrism would
    render it as bold.
  - 18 bullets exist only in the 9 variants and are not synced.
  - Tests: `internal/kbsync/tags_test.go`; goldens in `internal/kbsync/testdata`.
- **Ranking and KB matching (branch `rank-relevance`, 2026-10-19), open items:**
  - Live since 2026-10-19 (main `ab1d4d5`, installed app): the config has `kb.bank`,
    `target_summary`, `semantic.snapshot` and, approved by the owner, `rank_penalties`
    `[{"slot": "seniority", "values": ["senior"]}]` (backup `.state/config.json.bak-rank-relevance`).
    `vani semantic warm` scored all 1,682 triaged postings in 2 min 44 s, none failed.
  - The senior penalty is mild by design: it scales with the reading's confidence, and the live
    senior readings imply about 0.17-0.24 (gates 0.82-0.87). Without the embedding part it takes
    senior readings in the top 20 from 13 to 4 (rankeval real-ledger test; proxy NDCG@20 0.792 →
    0.924, the proxy does not read seniority). With embeddings on, `vani jobs` still lists 7 in
    the top 20: those roles match the knowledge base well. Owner's decision: leave it as is and
    measure again on or after 2026-10-26 (baseline 7 of 20). Count senior readings in
    `vani jobs list --sort priority --limit 20 --json` (`.jobs[].triage.seniority`), run with
    `VANI_CONFIG` and `VANI_STATE_DIR` set to the live `.state` paths. A `title_signals.read`
    for "Senior"/"Sr." is the other lever.
  - ~~Postings scored while `devprism.binary` was empty lack coverage in the live top 20~~ —
    resolved: on 2026-10-20 a fold of the live ledger found 2,287 of 2,301 digested postings with
    coverage and rank (`vani rescore` exists for the rest).
  - The Mac app does not show `score_factors` or `semantic.evidence`, and never passes
    `--half-life` (Score's default is 10 days).
  - Resolved by policy (2026-10-20, docs/RANKING_PLAN.md): at half-life 10 an excellent
    21-day-old posting still ranks below a mediocre same-day one by priority ("what is new"), and
    the digest's Top open section ranks by Relevance ("best open role"), where it leads.
    `TestRTSharpRecencyBuriesExcellent` asserts that and no longer skips.
  - Closed on this branch: displayed `relevance` rests on the known parts (`relevance_known`);
    `vani jobs mark`/`note` rank with the marks as written; the digest ranks with the same drop-rule
    penalties, rank penalties and title signals as `vani jobs` (`cmd/vani/rankconfig.go`); the
    semantic warm runs before triage too; the score file is keyed by model and the warm holds an
    inter-process lock; an escalation shadow's disagreement does not lower confidence (only a
    Lappi-style shadow's does, as DisagreeConf was tuned on those pairs).
  - Checked 2026-10-19: a `-tags tessl` binary signed as bundle.sh signs the helper (hardened
    runtime, Apple Development, identifier dev.vbcr.vani.cli, no entitlements) runs EmbeddingGemma 2
    on Metal with the same results as unsigned. The full app bundle itself was not rebuilt.
  - Tessl's archive pins gusset `984209b`, while the Go side of gusset is the live
    `devtools/gusset` checkout; tessl's frame-version check fails the load on drift.
  - `extension/src/relevance.ts` still scores pages with its own in-page algorithm, not Score.
  - A generic text-vector cache in `internal/semantic` (for answer dedup and near-duplicate
    postings) belongs to the "Embedding unification" session. Until then scores are keyed by
    posting key and text hash: the same JD under several keys is embedded once per key, and a KB
    edit re-embeds every posting (posting vectors are not kept).
  - Similarity breaks title-rank ties in `advance` order but drops nothing, so it saves triage
    tokens only through ordering under `advance_per_run`.
  - An undated posting from its board's first crawl has unknown age. It no longer takes the floor
    (0.25) for good: Score reads it as first seen `SeenDays` ago plus `UnknownAgeDays` (1.5
    half-lives when unset), so freshness is about 0.5 on the day it is seen and falls from there
    (2026-10-20, owner's request: a strong Google posting scored 19 for relevance 75.9, now 39.1).
    This retires the invariant "a known age never scores below an unknown one"; `rankeval` does
    not model `SeenKnown`, so its 60%-undated world (NDCG@10 about 0.45) was not re-measured. The
    live ledger's dated postings average freshness 0.34, so the prior leans toward surfacing: 5 of
    the live top 20 are now undated, 0 before. Google's adapter has read `posted_at` since
    2026-10-19 10:58, after its first crawl; `reconcile.go:219` backfills it on the next crawl, which
    makes these postings dated.
  - Meaning leads, keywords tie-break (2026-10-20, owner's request): `DefaultWeights` now has
    Semantic 0.35 (was 0.25) and Keyword 0.03 (was 0.10); fit, coverage, title and employer are
    unchanged. A keyword-rich posting distant in meaning (semantic .55) used to outrank a close
    one (.80) with no keywords. rankeval's NDCG@10 is flat across these weights (0.7341 → 0.7346),
    so this rests on the principle. Live, the top 15 all read semantic 0.72 or more (69 of 1,682
    postings are at 0.95 or more), so among the best the embedding barely separates them and fit and
    freshness decide the order.
  - Age-neutral employers and a sharper knowledge-base match (2026-10-20, owner's request: tune for
    their work and knowledge base; Google has an application cap, so its date matters little).
    - `age_neutral_companies` (config) → `RankContext.AgeNeutral` → `Inputs.AgeNeutral`. An
      undated posting of such an employer that Vani has seen is held at `NeutralFresh` 0.78 and
      does not age; the fresh factor reports `known: false, note: "age_neutral"`. A date the
      board gives is used as for anyone, and with nothing seen at all the floor stays (missing
      input is never a bonus). The list is the owner's to fill: no employer is built in. On a copy
      of the live ledger with `["Google"]`, the Google "Software Engineer III, AI/ML" posting goes
      from priority 40.9 to 61 (rank 6 → 1) and "TPU Efficiency" from 35.2 to 53.2. A flat 0.78
      puts them above the live dated postings' average freshness of 0.34 on purpose.
    - Not done: `advance` ordering (cmd/vani/advanceorder.go) builds its own `RankContext` with no
      config, so it still ages these postings; it only orders what triage reads first.
    - `internal/semantic` Version 2 → 3. (1) `genericLine` drops degree, soft-skill, years-only and
      work-authorization lines from the match (the posting keeps them). Against the real bank and
      model a bare "Software Engineer" with four such lines scored 0.80 beside 0.81 for an
      LLM-inference posting; with the filter and the discount below it is 0.62 beside 0.83
      (`generic_real_test.go`). That test first asserted a 0.25 margin, then "thin", and now asks for
      0.15 (measured 0.21): the posting is a bare title (weight 2) plus a team-practice line, which no
      rule separates from work, so it keeps two high chunks; the test was lowered to what the design
      can deliver, not tuned until green. (2) Fewer than 8 distinct chunks discounts the score by
      (n/(n+2))/(8/10); full evidence is unchanged. (3) Above 0.8 the score bends toward 1 (tanh)
      instead of clipping. Re-scoring all 1,682 live postings in a throwaway copy (2 minutes):
      postings at exactly 1.0 went 37 → 0, at 0.95 or more 69 → 40, Spearman against the old scores
      0.995, and the top 25 by semantic overlap in 16 of 25 (the old top was a 37-way tie at 1.0).
      `ledger_real_test.go` repeats this against any ledger.
    - Limits found: the embedding cannot tell a company's domain from the job's function (Baseten
      "Product Marketing Manager, Post-Training" reads 0.69, a sales role at an AI company 0.49); the
      gate and role fit do that work. A team-practice line such as "use AI-assisted coding and agentic
      code review" matches an agent project at 0.80 whatever the job, and no rule separates it from
      work; the Amazon "Fees Tech" posting keeps semantic 0.84 on two lines like it. A line repeated
      across one employer's postings would find them, which needs a persistent line-frequency table.
    - The cached scores from Version 2 are ignored until `vani semantic warm` reruns, and every
      posting takes the 0.40 prior until then. `warm_per_run` defaults to 1,000, so run
      `vani semantic warm --max 5000` once after installing the new binary (about 2 minutes for
      1,682 postings). The installed app's `vani` still runs the old ranking until it is rebuilt.
    - `genericLine` leaves out "fast-paced" on purpose: "Work in a fast-paced environment shipping
      CUDA kernels" is a work line (`generic_test.go`).
    - Built after the owner's go-ahead (2026-10-20): `internal/decide/kbmatch` and `vani kbmatch`.
      A Vani-local `career.kb_match` task (like `jdreasons`: no change to the shared `decide`
      module, the pinned `jdtriage/fixture.json` or Lappi), answered by the llm backend by
      default, or by the Liquid decision model (`kbmatch.backend: "liquid"`; the earlier value
      `"jev"` still loads with a deprecation warning) when asked. The decision model is not
      the default because `role_fit` is already its read and this one should be independent.
      Answers live in `kbmatch.json` beside the ledger, not as ledger annotations, so a run needs
      no ledger lock, `internal/pipeline` is untouched and the daemon is unaffected. Score gains a
      seventh additive part (`Weights.KBMatch` 0.15) that is left out entirely when a posting has
      no answer, so an unasked posting's score, relevance and factor list are byte-identical to
      before. The 15% is an unmeasured choice: rankeval has no judged worlds, only the invariant
      that closer options never score lower and the part never gates.
    - Added the same day (owner: "can the embedding model and the decision model be used; a
      cheaper model like sonnet or haiku"):
      - `kbmatch.model` (and `--model`) picks the llm model on its own. It is not
        `llm.triage_model`: that setting also moves the triage LLM backend and escalation
        (`wire.go`, `escalate.go`), so setting it to haiku would have changed `role_fit`'s
        last-resort reader, which nobody asked for. `kbmatch.model` falls back to
        `llm.triage_model`, then `llm.model`. The dry run prices the chosen model at Anthropic's
        published rates (`anthropic.PriceOf`), as the daily cap meters it; the configured prices
        apply only to the configured model and to a model the table does not know.
      - `kbmatch.backend: "liquid"` (or `--backend liquid`; `jev` is the deprecated name) asks the decision model over OpenRouter
        with option descriptions and the same question text, from the OpenRouter cap. Its
        probability is kept. Tested over a local server, not against OpenRouter.
      - The embedding model picks, per posting, the eight knowledge-base lines closest to it
        (`semantic.Matcher.Nearest`: best cosine of each profile line over the posting's chunks,
        stack lines and titles left out, near-duplicates collapsed) and the question carries a
        compact digest (1.3 KB on the live bank, was 6.1 KB) plus those lines. Against the real
        bank and model the closest line to an inference posting is 0.80 and to a nursing posting
        0.68, with at most two of five lines shared (`nearest_real_test.go`). A failure to load
        the model, or on one posting, sends the full digest instead and says so. Whether the
        focused question yields better answers than the full digest is unmeasured: no model was
        called. The answer's identity does not depend on the picked lines (it is keyed to the
        bank, target and posting text), so the Jobs list needs no embedding model to find it; the
        entry records `mode` and `backend` for audit.
    - Not exercised: any provider call. The tests use a fake `decide.Decider` and a local
      server standing in for the decision model. This environment holds neither `ANTHROPIC_API_KEY` nor
      `OPENROUTER_API_KEY`, so `vani kbmatch run` stopped at "no credential for anthropic" on the
      first real attempt, before any request; the prompt's wording (`kbmatch.Prompt`) and the
      reply parse against a real model are unverified. First real run: `vani kbmatch run
      --dry-run`, then `--top 5`, then read the `kb_match` factor on those jobs.
    - Cost (dry run on a copy of the live ledger; 643 of 1,682 postings are not mismatch
      readings; at most 144,000 input tokens for the top 40, 3,600 a posting before the
      embedding model shortens it), typical / at most counting every reply at its full
      1,280-token budget: top 40 on haiku-5-5 $0.02 / $0.04, sonnet-5-5 $0.35 / $0.80,
      opus-5-5 $0.70 / $1.60; all 500 on haiku $0.23 / $0.51, on sonnet $4.54 / $10.19.
    - Hazard: the config loader rejects unknown keys, so a `vani` built before a key existed
      fails to read a config that carries it. `vani jobs` does not fail: it drops the
      target-keyword marking, the semantic scores, the title signals and the drop rules and puts
      the reason in `insight.warning` (checked: an older build lists priorities with no semantic
      match); `run-once` and `daemon` refuse to start. State as of 2026-10-20: the live config
      carries `age_neutral_companies: ["Google"]`. The repo-root `vani` and `build/vani` accept
      it (main merged it); `build/vani-fix` and the app's installed helper (`Vani Apply.app`,
      built before that merge) do not, so reinstall the app before relying on the key there.
      The `kbmatch` key is not in main yet: leave it out of the live config until this branch is
      merged and every `vani` that reads the config is rebuilt. `vani kbmatch run --model
      claude-haiku-5-5` needs no config key.
    - Not built: a daily stage. The command is run by hand; wiring it into the pipeline would
      touch `internal/pipeline` and needs its own decision about when it may spend. The batch is
      not concurrent (one question at a time; the time per question is unmeasured).
  - Lappi's calibrated score is not used for confidence (an answered Lappi reading counts as
    `AnsweredConf` 0.7): Lappi's score is a top-two margin, not a probability, and decide keeps
    the two apart on purpose.
- **Employer lists need a yearly re-import** (IRS eo1-eo4 and IPEDS HD2024 imported 2026-10-18 into
  `.state/state`, 1.6M names). Recheck the IPEDS codes in each year's dictionary (docs/EMPLOYER.md).
  Runs read the derived `index.view` (0.09 s / 69 MB a lookup, was 3 s / 490 MB). Import still loads
  the full index: re-importing eo3 into it takes about 6.3 s and 770 MB at peak (was 6.6 s / 1.0 GB).
- **LCA imports are one file per fiscal year.** Quarterly files are cumulative, so importing Q2
  and Q4 of one year double-counts. Re-importing identical bytes replaces the earlier import
  (keyed by the file's sha256).
- `decide.DailyCap` is safe within one process only; the daemon and a manual `run-once` at the
  same moment could under-count a decision-model (OpenRouter) charge.
- DevPrism reports no aggregate score; the rank is must-have coverage until a better definition
  exists.
- **Vani Apply Mac app, unverified on a live system** (`macos/README.md`):
  - Safari loading the hand-assembled appex: `pluginkit -m -p com.apple.Safari.web-extension` after
    the app is first opened.
  - Whether a development-signed extension needs "Allow unsigned extensions".
  - Signed host/appex opening the App Group container without a prompt.
  - A live put/get from each browser.
  - Safari's native message size limit (undocumented; the bank is capped at 900 KB for Chrome's
    1 MB).
- **Safari and promise-returning `chrome.*`:** `background.ts` awaits `chrome.tabs.query`,
  `chrome.tabs.sendMessage`, `chrome.scripting.executeScript` and `chrome.storage.local.*`. Apple
  documents the `chrome.*` alias but not that these return promises. If the live Safari test shows
  them returning undefined, add a `dist-safari` prelude in `build.ts` that aliases `chrome` to
  `browser`. The native transport already prefers `browser.runtime.sendNativeMessage`.
- **Safari booleans:** the store requires a real boolean for `captureSelfId` and `review`. If Safari's
  bridge delivers JS `true` as a plain NSNumber, every Safari write turns self-ID capture off. The live
  check: a Safari put with `captureSelfId: true` must read back true.
- **Mac app deletions do not win over a browser offline copy:** answers written to
  `chrome.storage.local` during a host outage are merged back by `updatedAt`, so an answer deleted
  in the app meanwhile can return. There are no tombstones yet.
- **Claude wiring (2026-10-18), not yet exercised live:**
  - **No real Opus call yet.** Agent shells cannot read the Keychain item `anthropic-api-key`, so
    no paid call has been made. The first one is a Draft click in Vani Apply, after setting Settings ▸
    Claude drafting to `.state/config.json` and `.state/state`. Its acceptance check: a draft returns
    and `.state/state/budget/llm-<day>.json` records the charge.
  - **The pipeline still needs the key in its environment.** `run-once` and `daemon` have no
    launcher that injects it (the `manvi` shell function covers only `manvi`). Running them needs
    `ANTHROPIC_API_KEY` exported for that command, or a `vani` shell function like the `manvi` one.
    A launchd agent would need its own injection.
  - **First-run cost.** With no decision model and no title prefilter, every live posting goes to Opus for
    triage, at roughly $0.01 to $0.03 each. On 9 boards the $10/day cap runs out on day one. Postings
    the cap refuses now stay `live` and are retried the next day (`ErrTriageUnavailable`). Before this
    change they became `unsure` and were never triaged. The title prefilter (`title_signals.read`,
    built 2026-10-19, see "Title prefilter") stretches the budget once it is enabled.
  - **First `run-once` (2026-10-18 21:15) used a stale `build/vani`,** built before the
    pricedProvider fix. Every LLM call was refused locally, so $0 was spent. 300 postings went
    live → unsure → scored on that non-answer. `vani retriage` (new; `--dry-run` lists) returned
    them to live. It is the repair for any future outage that predates `ErrTriageUnavailable`.
    The pipeline also caps each run at 300 postings, so one run is at most 300 triages plus their
    notes.
  - **Second `run-once` (21:20): Anthropic refused every request with a 400** (300 refused
    attempts, $0). `vani draft` showed why: the owner's key is not scoped to a workspace, so each
    request must carry `anthropic-workspace-id`. Vani built the adapter with `anthropic.New`,
    ignoring Manvi's `ANTHROPIC_WORKSPACE_ID` (and `ANTHROPIC_BASE_URL`). `provider()` now uses
    `NewForWorkspace` as Manvi's CLI does, and Vani Apply has a Settings ▸ Claude drafting
    workspace field that it passes to `vani draft`. Either export `ANTHROPIC_WORKSPACE_ID` with
    the key, or replace the Keychain key with one created inside a workspace.
  - **Postings awaiting triage were invisible (2026-10-19).** The app's ledger held 3,027 postings,
    but only the 283 that reached a digest were listed. All 656 Anthropic postings and 1,983
    others were still `live`, because each run triages at most 300 and no view lists untriaged
    postings. The LLM budget file showed 1,098 refused attempts, but no record of why: only the LLM
    backend's errors were printed (to stderr), and the run kept none of them. Now:
    `advance_per_run` sets the cap (default 300, at most 5000). The run record and
    `status --json` carry the `advance` report and `backend_errors` from every decision backend
    (OpenRouter, LLM, Lappi, local, and the notes picker). `jobs list`/`stats` report `pending`,
    and the digest and the Jobs tab footer show the count. Draining 2,639 postings at 300 a run
    takes 9 runs. Raising the cap is the owner's spend decision.
  - **A board that failed to list was invisible (2026-10-19).** Intel's board (`wd intel/External`
    on intel.wd1.myworkdayjobs.com, search "LLM") answered total=35 when probed live, yet the
    ledger held no `wd:intel` record and the run record did not say why. A board whose listing fails
    (one bad Workday detail fails the whole board, by design: a partial listing would age healthy
    postings as absent) only reached stderr. Now the run record and `status --json` carry `boards`:
    the configured, read, failed, skipped and not-reached counts, the postings listed, and one entry
    per board (ATS, token, company, outcome, listed count, reconcile counts, and a one-line error
    of at most 300 runes for a failed or skipped board). The entries are bounded at 100 boards and
    32 KiB; failed and skipped boards are kept before read ones, and the cut is counted
    (`unrecorded`). The totals are always exact. A cancelled run keeps the boards read before it and
    the one being listed (failed), and counts the rest as not reached. The record reader's bound went
    from 64 KiB to 256 KiB. A worst-case record, with every bound full of six-byte-escaped text, is
    85 KB (`TestWorstCaseRunRecordIsReadable` holds it under half the bound); full backend errors
    plus full board entries would have passed 64 KiB. The Mac Pipeline tab shows the
    boards that were not read, and a run that succeeded with one is a warning, not healthy. Also
    fixed: `cleanText` (behind `oneLine`) wrote a pending space or newline after its bound check,
    so every bounded line could keep one rune more than its limit. Not done:
    - **Why Intel failed is inferred, not known.** Four live probes through the real adapter and
      egress client listed 35 postings with no error (36–40 s each). In the 09:57 run the ledger
      shows NVIDIA reconciled at 09:59:52 and Adobe at 10:01:12. Adobe's 47 details at Broadcom's
      rate (7 in 9 s) take about 55 s, so Intel ran for roughly 20–30 s before it ended with no
      records. That fits a transient detail failure partway through, which failed the whole board
      by design until 2026-11-16. Since then a GET that times out or has its connection reset is
      sent once more (`srcutil.retryTransport`), and in the eight bounded-detail adapters a detail
      that still fails transiently (`srcutil.Transient`: timeouts, resets, 502/503/504/52x; never
      500, 429 or a shape error) is left for a later run: a stored posting is returned as stored
      and a new one is left out like a deferred row. This applies only where a new row can be
      deferred, and only up to `srcutil.MaxMissed` (at most 3) per board. The count is
      `Unanswered` in the board's `details` log line. The run record does not carry it yet.
    - **An older installed `vani` reading a new record over 64 KiB reports the last run as unknown.**
      Rebuild the installed binary with the app.
  - **Safari can't draft.** Its sandboxed appex cannot start `vani`, so the draft op answers
    `unsupported`. Fixing that means XPC to the app, or a request queue in the group folder that the
    app serves.
  - **Mark Applied from the extension (2026-10-19).** The extension offers to mark a tracked job
    Applied after a final Submit, or from the popup on any page (`jobFind`/`jobMark` native ops,
    `vani jobs find --url`; `extension/README.md`), in Chrome (native host) and Safari (agent XPC).
    Done: gh_jid and other job-naming parameters, Greenhouse embeds, apply sub-pages, frames,
    offers kept in `chrome.storage.session`, a toolbar badge, the Jobs tab reloading when the app
    comes to the front. Checked end to end with the built `vani-apply-host` and a real `vani` against
    a seeded ledger (finds, mark, refusals, no shell). Not done or not checked:
    - **Not run in a live browser.** Loading the unpacked extension in Chrome, the Safari appex, and
      the agent over a real launchd Mach service (Login Items) were not exercised; the XPC calls were
      tested over an in-process connection and the extension through `bun test` and `test/dom.html`.
    - **Submit is not watched on hosts the manifest does not list** (a company careers page). Widening
      the content-script hosts widens what the extension can read, which is the owner's call; the popup
      row covers those pages on demand.
    - **A fixed set of job-naming parameters** (`internal/joburl.IDParams`, mirrored in
      `extension/src/applied.ts`). A board that tells jobs apart by another parameter is "ambiguous" or
      unmatched, never guessed; add the name to both lists and the shared vectors.
    - **Form submitted by script with no Submit button** gives no offer; the popup row still works.
    - **A frame the top frame cannot reach** (no content script there) shows the question inside the
      frame, which may be small.
  - **Vani Apply launches anthropic drafts through `anthropic-account` (2026-10-19).** The app and
    the Chrome host no longer read the Keychain or keep a workspace id. When the config's
    `llm.provider` is anthropic they start `anthropic-account exec [--account NAME] -- vani …`, and
    the account comes from a Settings picker fed by `anthropic-account list --json`. That replaces
    the workspace field above, and it means a Keychain prompt is now the launcher's (`security`, up
    to 2 min). Two things are open: it has not been run live against the API, and it is not
    installed in `~/.local/bin` yet. Vani still ignores `ANTHROPIC_API_KEY_FALLBACK`, because
    `cmd/vani/wire.go` builds the adapter without arming the fallback.
  - **The host's Keychain read has no timeout.** An unanswered macOS prompt leaves a Chrome draft
    waiting until the extension's own timeout fires. On the anthropic path the read is now the
    launcher's, inside the draft's own 150 s ceiling.

## Skill gaps: `vani jobs gaps` (built 2026-10-19, branch `jobs-gaps`)

- **Not measured on live data.** The live ledger was empty and the config had no
  `target_summary` when it was built, so it has run only on test fixtures and a seeded scratch
  ledger. After the next `run-once` with DevPrism on, run `vani jobs gaps --view all` and check
  that the top rows are skills you actually lack.
- **Keyword gaps need a target summary.** Without one, only DevPrism's gaps are counted and the
  command says so. With a one-line summary, most job keywords count as "not named", which is why
  DevPrism's gaps rank first (by `missing_weight`) and keyword-only gaps follow.
- **DevPrism phrases that are not vocabulary terms are not counted.** `gap.missing` is free text;
  only what `internal/jobinsight/vocab.txt` recognizes aggregates across roles. A requirement
  DevPrism names in words the vocabulary lacks ("on-call rotation experience") is left out, never
  guessed; adding the term to the vocabulary brings it in.
- **The Mac app does not show it yet.** `jobs gaps --json` is the contract (flat: `roles`,
  `with_missing`, `target_known`, `total_gaps`, `gaps[]` with `term`, `cat`, `roles`, `missing`,
  `weight`, `missing_weight`, `companies`, `examples[]`). A "Skills to build" panel in the Jobs
  tab's Insights would read it the way the charts read `jobs stats --json`.
- **Merged into main** (2026-10-19). The only conflict was the `cmdJobs` usage string, which both
  sides rewrote; it now reads `"jobs: expected list, stats, gaps, folders, show, find, ingest, mark
  or note"`.

## Ranking measurement (branch ranking-measure, 2026-10-20)

- Plan, findings and phase status: `docs/RANKING_PLAN.md`.
- Built: `internal/feedback` (impressions and audit judgments beside the ledger), the digest's
  Top open and Explore sections (`digest.top_open`, `digest.explore`), `vani audit` and the
  age-neutral advance order. The recency red-team case is policy now, not a skip.
- Open: the Mac app's New / Top open sections and an audit sheet wait on the uncommitted
  JobsView/JobsModel work in the main checkout. Fail-open and notes-gate counts are on the run
  record and the Pipeline tab (2026-10-23). The semantic floor and the agreement drop rule stay
  Phase 3. The Go Platt and weight fitter is the
  Phase 4-5 session's; they read `<state>/feedback/judgments.jsonl` and must refuse below 100 and
  150 usable judgments.
- An app that calls `vani jobs` does not log impressions yet: only the digest does. Adding a
  `vani audit shown` (or similar) for the app's visible rows comes with the app work.

## Rank learning: `vani rankfit` (built 2026-10-20, branch `claude/admiring-einstein-72e43c`, on `ranking-measure`)

docs/RANKING_PLAN.md Phases 4–5, machinery only: nothing has been fitted on live data (0 audit
judgments, 29 saves, 0 hides on 2026-10-20). The branch is rebased onto `ranking-measure` and
merges after it.

- **Merge with the exclude-config work.** `internal/config/config.go` gains `rank_weights_file`
  (one field after `age_neutral_companies`, and one entry in the absolute-path check). The main
  checkout has another session's uncommitted exclude work in that file: merge by hand, not by
  overwriting either side.
- **Labels.** The weight fit reads `internal/feedback`: `feedback.Latest` judgments (yes above
  maybe above no; skip labels nothing; the threshold is `feedback.WeightFitMin` on usable ones),
  then marks (saved/applied yes, hidden no), then impressions (shown and left unmarked is a no;
  never shown is no label). Only judgments are held out and scored. Platt reads `vani label`'s
  slot labels (`internal/eval`, read only), threshold `feedback.CalibrationMin` distinct postings
  per backend. An audit judgment of a dropped posting is not used as a slot label: "would not
  apply" does not say the reading was right.
- **Recorded scores, one approximation.** A judged or shown posting is fitted on the factors
  feedback recorded then, which is what the owner saw (`rankfit.ItemFromScores`). Those hold
  known parts only, so an unknown role fit takes the prior. ScoreWith gives an option that is set
  but unanswered its ordinal value instead; the record cannot carry that
  (`TestItemFromScoresMatchesItemFrom` pins the one case). A mark nothing showed is scored now.
  Recorded factors were computed under the calibration of their day, not this run's.
- **Shown-but-unmarked negatives are many.** The digest logs every role it lists, so passed
  postings will outnumber saves. Only held-out audit judgments decide whether the file is
  written, so a mark-driven fit that does not order judgments better is refused. If passed
  postings swamp the saves, weight them down or keep only those shown above a saved one.
- **Per-slot calibration (owner decision).** Calibration pools every triage slot of a backend.
  `vani label` asks every slot, so calibrating per (backend, slot) would cost no extra labels and
  would keep easy slots from lifting role_fit's confidence. The change: `Slot.Name` from
  `SlotOf`, calibration keyed `backend/slot`, and `PlattSamples` grouped the same way.
- **The company factor is left out of the fit.** It is learned from the same marks the fit
  trains on, so including it would reward the fit for reading its own labels. Accuracy is
  reported on `log match + log gate + log fresh`, for the fitted and the hand shares alike; the
  live Score still multiplies the company factor.
- **Gate and freshness are not fitted, only diagnosed.** `Weights` has no exponent for them;
  the file carries the seven shares and the calibration. `rankfit` also fits free gate and
  freshness exponents and prints them: far from 1, they say the gate or freshness constants
  (`Mismatch`, `UnsureGate`, `FreshFloor`, `HalfLifeDays`), not the shares, are what is off.
- **Calibration is keyed by the backend as recorded.** Legacy `jev` rows calibrate separately
  from `d1-ultra` rows (no `eval.Names` mapping at score time), so each needs its own 100
  judged postings. kb_match readings carry no backend and stay uncalibrated.
- **`advance` order ignores the file.** `cmd/vani/advanceorder.go` builds its own context from
  run options, not the config's rank weights; it still ranks by the hand weights. `vani audit`
  scores with the file (its context is `vani jobs`'s).
- **`--dry-run` exits 0 even when it says "would refuse".** It is a count, not a readiness probe;
  read its "would run" lines, or run without it.
- **A weight fit that does not beat the hand weights is not written** (exit 1). Phase 5's exit
  also asks that the labelled set replace the synthetic rankeval worlds: not done.
- **Not run on the live state.** `vani rankfit --dry-run` against `.state/state` was not run
  from this branch.

## Board expansion and the triage backlog (2026-10-22)

The owner added 60 boards (79 in all). A list-only run put 8,525 untriaged postings in the ledger,
and the owner read the empty Jobs tab as a sync failure. Five branches merged on main (`61b7397`,
`6af2490`, `c65bc60`, `dde9125`, `9218e2a`):
- the Eightfold v2 fallback (Netflix)
- Workday `wdN.myworkdaysite.com` hosts (Snap)
- Ashby `board_name` (Hippocratic AI)
- a 1 MiB icon cap (OpenAI)
- list-only runs that need no backend
- `jobs list --view pending` and the Awaiting triage tab
- the `schedule not kept` warning in `status` and the Pipeline tab

Verified on merged main: `go test ./...` (60 packages ok), `swift test` (564, 0 failures), and
`bun test extension/test/` (1192, typecheck ok). A list-only run of Snap, Hippocratic and Netflix
against a scratch state dir (`tmp/e2e-newsources`) listed 28, 50 and 77 postings with no key.

Left open:
- **Contract change.** `sources.Board` gained `board_name` (Ashby only). Any vani built before
  `6af2490` refuses a config that uses it, and it refuses `myworkdaysite.com` hosts too. Rebuild
  every installed vani (the app's helper, any daemon) before adding those boards.
- **Extension.** The extension does not recognise `myworkdaysite.com` pages as Workday
  (`crawler.ts` `WD_HOST`, `scraper.ts`, `portal.ts`). Only `applied.ts` `postingKey` folds them.
- **`jobs find --url` on a live posting returns no `row`.** `extension/src/jobrow.ts`
  `parseFindRow` treats that as "no row". This was read in the code, not run in a browser.
- **Swift decoding.** Fixed (2026-10-22). `Job.untriaged` and `Job.prefilterDrop` are `Lenient<>`
  behind the same optional properties (`untriagedWire`, `prefilterDropWire`): a wrong-typed value
  reads as nil (a triaged row) and the list survives.
- **Speed.** The custom `Job` JSON encoder on the list path is not benchmarked.
- **v2 and pcsx ids are inferred, not verified, to be the same.** No host serves both APIs. Keys
  stay `ef:netflix.com:{id}`. Checked again on 2026-10-22 (Microsoft v2: 403 "Not authorized for
  PCSX"; Qualcomm and Microsoft pcsx: 200; Netflix v2: 200) and still not verifiable directly. What
  was verified is that each API's id is the id in its own site's public job URL: Netflix v2 row
  `id` 790316208720 = `canonicalPositionUrl` `/careers/job/790316208720` = the page's `og:url`
  and its embedded `pid`; Qualcomm pcsx row `id` 446720207388 = `positionUrl` = the job page's
  canonical URL and JSON-LD `url`; Microsoft pcsx `positionUrl` is `/careers/job/{id}` the same
  way. The job-URL id is one platform id per posting, so a Netflix v2 to pcsx switch would very
  likely keep keys, but no host answers both APIs to compare, so that stays inferred. If Netflix
  ever enables pcsx, compare one `id` per API before trusting existing keys.
- **Robots parsing was duplicated (fixed).** `page.parseAllowed` repeated `parseCrawlDelay`'s robots.txt
  group state machine. Both now read `parseRobotsGroups` (`internal/sources/page/robotsgroups.go`), one
  RFC 9309 group reader. `TestRobotsParsersMatchLegacy` runs both over 3,000 generated and 27
  hand-written files against the old functions, kept as a test oracle (`robots_oracle_test.go`).
- **Netflix costs one extra request per run.** The 403 pcsx probe runs every time; the result is
  not cached.
- **List-only still starts the local llama.cpp server.** Fixed (2026-10-22). `startRun` starts it
  only when the pass advances (`advance` true); `runnerFor` then neither warns that the local model
  is disabled nor that the shadow is unavailable on a pass that asks nothing. Inbox polls still
  advance, so they start it as before. Test: `cmd/vani/listonlylocal_test.go`.
- **Non-ASCII board names (closed 2026-10-22).** `sources.BoardNameProblem` now takes Unicode
  letters and digits (so `Zürich Labs`, `东京 科技`), still refusing controls, format characters
  (zero-width joiner, bidirectional overrides), non-U+0020 spaces, punctuation (`. / ? # % :`,
  fullwidth lookalikes included), invalid UTF-8, and names over 64 runes or 192 bytes. Combining
  marks are refused, because the standard library has no NFC and refusing marks is how the accepted
  set avoids one letter written two ways; the cost is that a script needing marks (Devanagari,
  Thai) cannot be a board name until `golang.org/x/text/unicode/norm` is an approved dependency.
  Lookalike letters are accepted on purpose: the name only ever reaches one fixed host's path.
  Open: `jobs ingest` derives the token for a spaced name as the lower-cased, hyphenated name, so
  a pasted `jobs.ashbyhq.com/Zürich%20Labs` page gets the token `zürich-labs`, a non-ASCII key
  part (keys accept it; the Mac app's key check refuses only whitespace and controls). Give it an
  ASCII slug with `watchlist add --token` if that matters. (A non-ASCII token was already possible
  before this change for an unspaced name such as `/データ`: `sources.TokenProblem` refuses only
  `:`, and the request path is percent-escaped.)
- **~~The schedule is not kept.~~ Fixed (2026-10-23, branch `worktree-agent-ac2e315dd6ab5a56f`),
  once the owner turns it on.** `vani launchd plist` still puts no key in an agent's environment,
  so the app now keeps the schedule itself: Pipeline ▸ **Run on schedule** registers a login item
  (`vani-schedule-agent`, `macos/README.md` item 6a) that runs `vani daemon` with the decision key
  read from the Keychain into the child's environment only. To enable: install the new app, open
  the Pipeline tab, turn the switch on, approve "Vani Apply" in System Settings ▸ General ▸ Login
  Items & Extensions; the warning goes once a daemon announces itself. Left open:
  - **Not run live.** Registration, the approval step, the first Keychain read from the new helper
    (it is a different signed identifier, `dev.vbcr.vani.schedule.agent`, from the app that made the
    item, so macOS may ask "Allow / Always Allow" once; unanswered for 30 s the daemon starts with the
    model off and `status` says so, then turn the switch off and on) and a real daily run from it were not
    exercised here: tests inject the key and never register anything. Only the supervisor against the
    real `build/vani daemon` was run.
  - **Two ways a model-less daemon stays model-less.** A key added after a refused or unanswered read is
    not picked up until the switch is turned off and on (a retry would prompt again); and `daemon.model`
    is read at the daemon's start, so a config edit that adds an OpenRouter model to a running daemon is
    not reflected until it restarts.
  - **An updated app does not replace the running daemon** (fixed 2026-10-24: the daemon records its
    executable's inode, size and mtime at start and exits 75 between runs when the file at that path
    differs, `cmd/vani/binarywatch.go`). Where it logs `could not identify its own binary`, turn the switch
    off and on (or Register Again) after reinstalling.
  - **`daemon.json` gained `model`.** An older installed `vani` reading it rejects the file as corrupt
    (its reader is strict) and reports no daemon; the new reader tolerates unknown fields. Rebuild every
    installed `vani` together.
  - **The anthropic provider's Keychain prompt is the launcher's** (`anthropic-account exec`) and is not
    bounded by the helper; a daemon that waits on it has not announced itself yet.
- **Job sites and new adapters (built 2026-10-27).** Gem (`gm`: Groq, Modular), Workable (`wk`:
  Hugging Face), Avature (`av`: Two Sigma), SmartRecruiters (`sr`: ServiceNow), Oracle HCM (`oc`:
  JPMorgan Chase), IBM careers (`ib`: IBM, Confluent), D. E. Shaw (`ds`), Atlassian (`at`),
  Rippling (`rp`), and XML job feeds (`fd`: Shopify) are now implemented as dedicated adapters
  and merged to `main`. Remaining unsupported, each checked 2026-11-17:
  - **Meta** is built: `mt` (`internal/sources/meta`), at the owner's decision, although
    `www.metacareers.com/robots.txt` opens with a notice that automated collection needs Meta's
    written permission (both paths it reads are allowed). Sitemap of ~1,360 jobs with no titles,
    so 150 job pages (~560 KB each) a run; about ten runs fill it.
  - **iCIMS** classic hosts (`careers-{x}.icims.com`, `us-careers-rivian.icims.com`,
    `experienced-arm.icims.com`, `careers-amd.icims.com`, `careers-ulta…`) all answer
    `Disallow: /`, so no `{tenant}.icims.com` adapter. iCIMS customers with an iCIMS Career Sites
    (Jibe) front end are read by `jb`: Rivian (`jb rivian`, host `careers.rivian.com`, 974 jobs).
  - **Uber.** Careers moved to `jobs.uber.com`; robots allows `/`, and `/en/jobs/sitemap.xml` lists
    806 `/en/jobs/{id}/` pages, but every job page answers a Cloudflare challenge (403,
    `cf-mitigated: challenge`) to a plain client. The old `www.uber.com/api/` search is disallowed.
  - **Citadel.** `www.citadel.com` (robots: allow, Crawl-delay 10) answers the same Cloudflare
    challenge for its career sitemap and `/careers/details/{slug}/` pages; `citadelsecurities.com`
    challenges even robots.txt. Lightpanda loaded `/careers/open-opportunities/` (200, 10 roles).
  - **Aurora** is not custom: it is Ashby `aurora-operations-inc` (`ab`), live since 2026-11-17.
  - Hardware companies, 2026-11-17: Cadence (`wd cadence/External_Careers`, wd1), KLA
    (`wd kla/Search`, wd1), HP (`wd hp/ExternalCareerSite`, wd5) and Western Digital
    (`sr WesternDigital`) on existing adapters; Dell (`oc dell/CX_1001`, host
    `enterpriseplatform.dell.com`, needed the own-domain Oracle host rule and lettered ids) and
    Nutanix (`jv nutanix`, the new Jobvite adapter; its own site is behind a Cloudflare challenge).
  - **Seagate** (`seagatecareers.com`) is SAP SuccessFactors Career Site Builder, not TalentBrew:
    sitemap of 310 `/job/{city-title}/{id}/` pages that redirect to `/job/{…}/{req}-en_US/`, no
    JSON-LD, labelled fields (title, posting date, requisition id, description) but no location
    field (only free text in the description and the slug's first words); the search list is
    rendered in the browser from `/services/`, which robots disallows. No adapter yet.
  - **Akamai** (`jobs.akamai.com`, Oracle HCM `CX_1`) answers 403 from its own edge to every
    plain request, robots.txt included. Not built.
  - Not yet located: Lam Research and NetApp (Eightfold; Lam and NetApp also
    show SuccessFactors markers). Applied Materials is Workday (`wd amat/External`,
    `amat.wd1.myworkdayjobs.com`, added 2026-11-17).
  - **Manatal** (`mn`, `internal/sources/manatal`, 2026-11-17): reads `api.manatal.com/open/v3/career-page/{token}/jobs/`
    and maps `www.careers-page.com/{token}` in `BoardFromURL` and `freehire`.
  - Added 195 more tech and profile-matched company boards on 2026-11-17 (126 general tech/quant/cloud/security
    boards + 69 AI/inference/GPU/Rust/robotics/quant profile-matched boards, 9,528 postings verified across
    `gh`, `ab`, `lv`, `gm`, `rp`, `bz`, `tm`, `wd`; live watchlist now 701 boards).
  - Added 2026-11-17 after a scratch dry run (1,542 postings, all with description and location):
    Riot Games, Pure Storage (board name "Everpure"), PagerDuty, New Relic, Fastly, YugabyteDB,
    Zscaler, SoFi, Samsung Semiconductor, PlayStation, Netlify (gh) and Fly.io (lv `fly`).
  - Open-source companies added 2026-11-17 (695 postings, all complete): Zed, Redis, Prefect, n8n,
    Tiger Data, InfluxData, Coder, Percona (ab); Canonical, Mozilla, Wikimedia, Mattermost,
    Upbound, Neo4j, Cline, MariaDB (gh). opencode's maker (Anomaly, anoma.ly) has no public board
    found on gh, ab, lv or wk.
  Arm (`careers.arm.com`) and Synopsys (`careers.synopsys.com`) are TalentBrew (`tb`) sites, and
  GitLab is Greenhouse (`gh gitlab`); a scratch `run-once --list-only` on 2026-11-17 read GitLab
  253, Arm 150 (the detail cap; 452 listed) and Synopsys 149 (713 listed), all with title,
  location and description. GitLab and Arm went on the live watchlist that day. Synopsys answers
  a closed job 302 to `/` while its sitemap still lists it, which failed the whole board; `tb`
  now counts a job page redirected to its site's home page as gone, within MaxGone. Add Synopsys
  only once a `vani` with that change is installed. **Sitemap gap:** Arm's sitemap names 452
  `/job/` pages against `data-total-results="571"` on its search page (Synopsys: 713 against
  750); `tb` reads only the sitemap, so about 119 Arm jobs are not seen.
- **An unnamed Swift test failure under load.** It was seen twice on 2026-10-22/23. The first time,
  the logo-cap agent's `swift test` ran beside a full Go run. The second time, the final-main
  `swift test` (642 tests, "1 failure (0 unexpected)") ran beside `bun test`. Neither run kept the
  failing line, and a rerun on an idle machine was clean. The next time it appears, keep the full
  output (`swift test ... 2>&1 | tee tmp/swift-test.log`) and grep it for `error:`, so the test can
  be named.
- **Monograms.** Hudson River Trading and Marvell have no logo: their sites answer 403 to every
  request. Reachable PNGs found 2026-10-22 on Wikimedia Commons, both fetched by `vani logos
  refresh --force` against a scratch state (fetched 2, failed 0): HRT
  `https://upload.wikimedia.org/wikipedia/commons/3/3b/HRT_Primary_Logo_-_Full_Color.png`
  (721x420, 9,943 bytes, CC BY-SA 4.0, credited to hudsonrivertrading.com) and Marvell
  `https://upload.wikimedia.org/wikipedia/commons/thumb/8/83/Marvell_Logo.svg/330px-Marvell_Logo.svg.png`
  (330x95, 3,277 bytes, a render of the SVG). Both applied to the live config on 2026-10-22
  (`watchlist domain` and `watchlist icon`; `logos refresh` fetched 2, failed 0). The Marvell mark is black on transparent, so it may vanish on a dark
  background; Marvell's own Workday page offers only an SVG (`/MarvellCareers/assets/logo`).
- **Microsoft Eightfold 429 is unexplained, and cleared by itself.** Re-probed 2026-10-23 00:16
  UTC with 5 requests to Microsoft hosts: `apply.careers.microsoft.com` robots.txt 200 (allows
  `/api/pcsx` and `/api/apply`), pcsx search 200 with 10 positions, so the 429 was a time-limited
  throttle, not a block of this IP. There is no other official endpoint to fall back to:
  `jobs.careers.microsoft.com` answers 301 to `apply.careers.microsoft.com/`, and
  `gcsservices.careers.microsoft.com` (the retired jobs.careers search API) fails TLS verification
  from here (its certificate does not name the host; not retried with verification off). v2 on the
  Microsoft host is 403 "Not authorized for PCSX", so v2 is no fallback either. No code change.
  The original note: on 2026-10-22 `apply.careers.microsoft.com` answered every
  pcsx search with 429, no `Retry-After`, an HTML 22-byte body, minutes after the last run. Whether it is a
  burst limit or a sustained edge block is not known; backoff (about 2-16 s, one board budget of 2 min) cannot
  outwait the second. The board now ends `rate_limited` and is retried next run. Pacing stays egress's 1 s per
  host; no `Crawl-delay` is in that robots.txt. Every srcutil source now retries up to 5 times, not 3.
  The cause is still unknown; what was missing (no run cap, no memory of a throttled host) is fixed
  (2026-10-22, branch `worktree-agent-a8080e8b372021eb2`):
  - **Run cap (fixed).** `listBoards` wraps the run in `srcutil.WithRunRetryBudget` (10 min,
    `RunRetryBudget`). Budgets nest: every wait is charged to the board's 2 min and the run's 10 min
    together, or to neither. Once the run's is spent a request that would wait gives up at once
    (`the run's retry budget is spent`): a 429 as `rate_limited`, a 503 as the plain status.
  - **Host memory in a run (fixed).** `srcutil.HostThrottle`, on the context beside the budgets: a host whose
    request ended 429 after its retries is in a probe state. The next request to it (the next board's)
    is sent once, with no retries; a 429 again blocks the host for the rest of the run (no request sent,
    error `host rate limited earlier this run; probed once`); a 200 reopens it. Requests that arrive while the
    probe is out wait for it (ending with their context); a request already retrying stops retrying once
    another finds the host throttled.
  - **Host memory across runs (fixed).** The throttle is seeded from, and written back to,
    `<state>/hosts/cooldown.json` (`srcutil.LoadCooldowns`/`SaveCooldowns`, written with `atomicfile`):
    `{"version":1,"hosts":{host:{"runs":N,"last":RFC3339}}}`. The next run sends one probe, no retries; a
    429 ends the host for the run and counts `N+1` (error `host in cooldown after N+1 rate-limited runs;
    probed once`), any 200 deletes the entry. Backoff: after the second consecutive rate-limited run a
    host is left alone, with no request, for 15 min, doubling per run to 6 h (`not probed until ...`);
    the first rate-limited run earns no window, and 6 h means a daily run always probes. A host no
    board reached keeps its entry; entries older than 30 days are dropped. Bounds: file read at most
    64 KiB (more is ignored with a warning), 64 hosts (most recent kept), count capped at 99, host
    names validated, a bad entry dropped and counted in a warning, a `last` in the future read as a window
    just over (so it is probed), an unusable or unsavable file a warning and never a failed run. A
    cooldown only changes how soon a board fails: the board is never reconciled, so no posting is aged,
    marked missed or dead. No run-record field or outcome was added (the board's `error` carries the
    message), so `Pipeline.swift` needs no change. Since 2026-12-06 an entry may also carry `until`,
    a Retry-After longer than a run waits, kept at most 6 h past the 429 (docs/RUNTIME.md, state
    files); the refusal then reads `the host asked not to be asked before ...`.
  - **Not covered.** Only requests through `srcutil` are remembered: the careers-page source (lightpanda) and
    `egress` pacing are not, and requests made outside the listing phase (pay look-ups, `jobs find`)
    carry no throttle. After a host answers 200 it is open again, so a host that serves page 1 and
    429s page 2 gets the usual retries on page 2 (bursty, not blocked).
- **An interrupted run never reaches the run history.** Fixed (2026-10-22). `dailyJob` calls `archiveInterruptedRun` (`cmd/vani/runhistory.go`) after the run holds the ledger and before it replaces `last.json`: a `running` record is written to `runs/history/<id>.json` with outcome `interrupted` (a new accepted outcome; no end time, since none is known), once and never over an existing entry. The ledger lock is the proof that no other run is live, so the record's pid is not asked (a reused pid, or this process's own pid after a failed final write, must not hide the run); the one check kept is that `daemon.json` does not name a live other process holding that pid. An unreadable `last.json` is reported on stderr and replaced; nothing is archived from it. An older vani reading the history shows an `interrupted` file as a problem row (it does not know the outcome). A run that died is archived at the next run's start, not before: until then it is `last.json` and `status` reports it as interrupted, as it did.
- **Nothing ties a log to its run.** Fixed (2026-10-22). The app starts `run-once` with `VANI_RUN_LOG=<state>/runs/manual.log` (an environment variable, so an older vani ignores it); `useRunLog` validates it (`checkRunLog`: absolute, no `..`, no control characters, a regular file or a new one inside the resolved `<state>/runs`) and `last.json` records it as `log`, next to a new `id` field (the run id). A refused path is said on stderr and not recorded; the run is unaffected. When the app rotates `manual.log` it finds the newest run in `last.json` and the history (`RunLogOwner`) that recorded this file and, if the log was last written during that run (60 s slack), names the rotated file `history/manual-<run id>.log` (else the old `manual-<time>.log`, never over an existing file). The newest claimant, not `last.json`'s run: a scheduled run the daemon made in between records no log. `runs failures` reports `history/manual-<id>.log`, else the recorded file unless a later run recorded the same path ("Log: not kept"); a run with no recorded log still lists the logs that exist. Left: daemon runs record no log (`vani.err.log` holds every run it made, so the report still lists it); a refused run (ledger locked) writes no record, so a following rotation can name its refusal text after the previous run only if that run's name is free and its mtime fits, which is rare and not guarded further.

## Scraped cards with glued titles (2026-10-24)

- **A generic listing card that is one `<a>` gave a title with its badge and location glued on.** Fixed in the extension, not the daemon (`extension/src/card.ts`, used by `scrapeGeneric` in `scraper.ts`). The 40 `pg:revolutpeople-com:*` postings ("Academy LeaderFeaturedOffice: New York") share one `first_seen` to the microsecond and carry `Description == Title`: one extension batch (`inbox.Batch.Postings` stores `Snippet` as `Description`), not the daemon's page source, whose every run of that board fails `RobotsBlocked` (the site's robots.txt, honoured on purpose) and whose `build` takes the description from the posting page. `scrapeGeneric` read `a.textContent`, which the DOM concatenates with nothing between sibling elements. The title is now the card's own headline or first run of text, `data-variant="status"` and badge/chip/pill elements are left out, and a `data-testid`/class `location` row becomes the posting's location ("Austin; Barcelona": its `|` separator elements become "; "). The snippet is what the card says beyond its title, empty when it says nothing: a card has no description, and handing the title back as one made the knowledge-base match read a one-line "evidence" and still mark the posting Thin. A card with no text outside badges and location is skipped; every walk is bounded (600 nodes per pass, depth 24) and fails closed. Tests: `extension/test/scraper.card.test.ts` over `extension/test/fixtures/revolutpeople-biorce-2026-10.html` (a trimmed capture: 68 cards, inline styles dropped).
- **Existing rows are corrected by re-saving, not by the daemon.** Keys are `pg:{token}:{sha256(canonical URL)[:24]}` (`posting.PageKey`), so the fix moves no key and makes no duplicate. A re-scrape sends the same URLs; `ReconcilePartial` finds each known key, the description hash differs (old text was the glued title, new is empty), the source text differs, so the posting takes the clean title and location, its triage/score annotations are cleared (`Changed`, status back to live) and it is triaged again. Needs: rebuild the extension (`bun run extension/build.ts`; `dist-*` are ignored), reload it, open the board's careers page and Save to Vani. Nothing re-reads the board otherwise: the daemon cannot (RobotsBlocked). A title-only change is not applied by an ordinary re-list (`refreshFields` keeps the stored title), which is why the empty snippet matters here.
- **Left: no description for generic boards.** The extension fetches posting pages only for Workday (`crawler.ts`); a generic listing card holds no description, so these postings stay Thin until a bounded detail fetch is built for them. Not built here (a new fan-out against a site whose robots.txt blocks the daemon).
- **Left: company "We have 68 open positions".** `extractCompanyName` falls through to the page's `<h1>` on a page with no site name; the saved board's company and every ingested posting's company carry it (also seen: "Join our team", title "Back to Careers"). `refreshFields` does refresh a company, so correcting the extraction corrects stored rows on the next save.
- **Left: `internal/sources/page/scan.go` takes the whole anchor text** (`htmltext.Text` of the `<a>`) as the third-tier title fallback (`page.build`: JSON-LD, then `<title>`, then anchor text). It has the same shape; it has not produced a bad row because the posting page's `<title>` comes first. Revisit if a board's pages share one `<title>` (this site's is "Careers home").

## Per-tenant ATS sources: Recruitee, Pinpoint, BambooHR, Personio (2026-10-27)

- **Built.** `rc`, `pp`, `bh`, `ps` (`internal/sources/{recruitee,pinpoint,bamboohr,personio}`). The token is the tenant's subdomain, one lower-case host label (`sources.TenantLabelProblem`, shared by `config.ValidBoard`, `config.BoardHost` and `srcutil.CheckTenant`), so each board allows its own host (`syrve.recruitee.com`, `workwithus.pinpointhq.com`, `sortitt.bamboohr.com`, `deskbird.jobs.personio.com`). The shared contract is in `internal/sources/goneparity/tenantparity_test.go`.
- **Left: Personio's XML feed is the only listing.** A tenant that switched it off answers 404 and reads as not found (the error says so). freehire falls back to `search.json` and says many tenants disable the feed (its own measurement of 2026-10-25, not repeated here); that second listing is not read here. A position with no English body is listed with its role line only.
- **Left: Pinpoint tenants set their own robots.txt.** `pinpoint.pinpointhq.com` (Pinpoint's own tenant) disallows everything; `workwithus` and `sunking` allow `/postings.json`. The adapter does not read robots.txt (the endpoint is the board's public JSON), so check a tenant before adding it.
- **Left: BambooHR reads at most 300 postings a board** (a detail request each, 500 ms apart by the adapter, plus the egress per-host interval, 1 s by default), and fails a larger board before any detail. The detail is the only source of the description, so there is no stored-detail reuse as Workday and SmartRecruiters have.
- **Left: `srcutil.Sections` and `srcutil.JoinDistinct` repeat what `workable.htmlSections`, `workable.joinComma` and `rippling.joinParts` do.** They are the shared form; those three adapters were not touched.
- **Left: a mixed-case token is refused** (`Acme`, where SmartRecruiters takes it): the token becomes a host name, which `config.BoardHost` and the egress allowlist compare lower-cased as written.

## Manual Sonnet reading (`vani jobs retriage`, 2026-10-24)

- **Built.** `internal/manualtriage` (append-only JSONL under `<state>/retriage/`, keyed by posting key and the hash of the text the model read; last wins; torn tail skipped; corrupt store fails closed), `RankContext.Manual` consumed in the one slot owner `SlotFor` (now `SlotFor(r ledger.Record, slot)`), the command in `cmd/vani/jobsretriage.go`, `manual_triage` on every job reply, and the app's Re-triage action. Display and ranking only (Rule 7).
- **Left: the replay/lock code in `internal/manualtriage` repeats `internal/marks`'.** Same shape (fold, torn-tail rule, flock with an in-process turn). `marks` is pinned by fifteen test files, so it was not refactored. The follow-up is one shared append-only-fold helper both call.
- **Left: only `role_fit` and the rank-penalty slots order the list.** The other slots (seniority, sponsorship, work mode) are stored and shown, and feed the ranking only where a `rank_penalties` rule names them. The list row's fit chip and the `--fit` filters still read the run's triage map (`Triage`), as they do for an escalated reading; the detail shows the manual reading beside them.
- **Left: the cap check before asking is advice.** `--dry-run` says `cap_reached` when what is left of the day's llm cap is under the call's reserved maximum; the metered provider is the gate (`cap_reached` is also its refusal). The reservation Manvi makes may differ from the estimate.
- **Left: `advanceorder.go` builds its own `RankContext` without the manual lookup.** It orders which unread postings the daemon triages first; a manual reading exists only for triaged postings, so it has nothing to say there.

## Application stages and "Quiet since applied" (2026-10-27)

- **Built.** `vani jobs mark KEY screening|interview|offer|rejected|withdrawn|unstage` sets what happened after applying; `jobs list --stage` filters; the digest lists applied, screening and interview postings with no change for `digest.QuietDays` (10) days. Stages live in `<state>/marks/stages.jsonl` (`internal/marks/stages.go`), not in `marks.jsonl`: an older vani refuses a `marks.jsonl` line with a mark, version or field it does not know (`compat_test.go`), so the mark stays `applied` at every stage and every older reader, the rank labels included, sees what it always saw. `Read` merges the stages in; `ReadMarks` does not open the file.
- **Behaviour of an older binary.** It never opens `stages.jsonl`: an applied posting at any stage reads as applied. If it applies the posting again, the applied time moves and the stage line stops naming it, so the posting reads as applied with no stage until the stage is set again. Rekey by an older binary leaves the stage under the old key. No older binary loses or misreads a mark.
- **Done: `vani jobs export`** carries Stage, Furthest stage and Applied columns after Mark, and the Repeat apply and Repost notes after Note (`cmd/vani/jobsexport.go`).
- **Left: the row badge** in the Jobs list still shows only the mark (applied); the stage is in the detail pane's Stage row and the row's context menu.

## Audit 2026-10-26 remediation and new adapters landing (2026-10-27)

- **Landed 10 new ATS & careers adapters:** Gem (`gm`), SmartRecruiters (`sr`), Oracle HCM (`oc`), IBM (`ib`), Avature (`av`), D. E. Shaw (`ds`), Atlassian (`at`), Rippling (`rp`), Workable (`wk`), and XML job feeds (`fd`). All wired through `config.ValidBoard`, `BoardHost`, the CLI, and extension ingestion recognition.
- **Native Excel Workbook Export:** `vani jobs export` via `internal/xlsx` (standard library only), with inline string encoding to prevent formula injection (`=`), supporting `--top N`, selection flags, and `--keys-stdin`.
- **All 18 confirmed findings / 19 tasks from AUDIT_REPORT.md (2026-10-26) resolved:**
  - `last.json` symlink, FIFO, socket, and character device refusal via `readBoundedFile` (`ft-f2cc5108`).
  - Daemon PID identity verification against process visibility, binary identity, and start time (`ft-0f3ac31c`).
  - Rejection of symlink leaves in marks, impressions, and manual-triage readings (`ft-22d7da5f`).
  - Scrubbing of spaced phone numbers, mailboxes, and work-authorization boilerplate from instructions and bullet text (`ft-c6f80c88`, `ft-948c9eb6`).
  - Panic recovery in `guardedRun` finalizing run records as failed (`ft-84d4fe25`).
  - Binary replacement watch on Windows and Unix (`ft-b7dacb8fd`).
  - Idle embedder joins before model close (`ft-9b6a727a`).
  - Int32 overflow guard for BankStore answer counters (`ft-d07a7b65`).
  - 50MB BankStore file read cap check (`ft-2a67d27f`).
  - Off-main-actor async disk operations for bank edits and activity logging (`ft-bafd7500`).
  - Extension single native messaging port caching and frame probe timeout splicing (`ft-10c5bf90`).
  - Extension bank cache generation handling with `fresh()` (`ft-f2c48591`).
  - Script-bound answer import picker avoiding inline `onclick` (`ft-94364021`).
  - Schedule agent SIGTERM wait reliability (`ft-8f7be158`).
  - Rekey metadata validation before rename (`ft-0c907f4e`).
  - Concurrent `requestRun` race prevention (`ft-dcd139bf`).
  - History flush regular file Lstat check (`ft-17728c6f`).
  - JSON-LD typed node selection improvements (`ft-e97abbbf`).
  - Workday 3-digit pod parsing and Ashby GraphQL fallback.
- **Merged to `main`:** Integrated via `audit-fixes` and merge commits `8ca5be6` and `c9bae07`.

## Ashby application-form summary (2026-10-27)

- **Built.** `posting.Posting.Form` (`internal/posting/applyform.go`, `apply_form`, omitempty) holds a bounded summary of the form's knock-out questions: sponsorship, work authorization, place lists, required experience/degree questions with fixed answers, required essays, required uploads beyond the resume, and the question counts. `internal/sources/ashby/form.go` reads it from the job page's public GraphQL (`jobPosting.applicationForm.sections[].fieldEntries[]`, no session; the "ashby" board answered on 2026-10-27, fixtures in `internal/sources/ashby/testdata/form_*.json`); `internal/applyform` owns what counts as a gate. A board read through the job-board GraphQL (the 404 fallback) gets the form in its existing detail request, and asks again without it when a reply errors with no posting at all. A board listed through the posting API reads it per new or changed posting (`NewWithForms`, wired in `cmd/vani/runwire.go`): `MaxFormsPerBoard` 60, `MaxFormsPerRun` 400, five failures stop a board's reads, 15 s a request, at the egress per-host pace.
- **Tri-state.** nil `Form` is "not read" (never read, a failed or skipped read, a null form, a shape this reader does not know, or a newer `ApplyForm.V`); a read form with no gates is a form with none. `jobs show` says "Application form not read." for an Ashby posting in that state. The listing never erases a stored form: `reconcile` carries it forward when a listing read none, and a form read for the first time or changed refreshes the stored posting (`refreshFields`) without touching status, triage or text.
- **Rule 7.** Annotation only. No engine rule reads the form; `jobs show` prints the form's sponsorship line beside triage's `sponsorship` reading and the JSON carries both untouched.
- **An older binary** ignores `apply_form` (`TestApplyFormIsAdditiveForOldReaders`, which also decodes into the struct as it was before) and, if it re-saves a posting, writes it back without the key; the next run reads the form again, so nothing is lost for good.
- **Left: Greenhouse.** Its public board API is documented to return the form with `?questions=true` (`docs/PLAN.md`, "Greenhouse needs no LLM"), which this repo's fixtures do not carry. Not built or verified here. `internal/applyform` is ATS-neutral so an adapter would only map its questions.
- **Left: no length limit for essays.** Live `LongText` fields carry no length key (`id`, `path`, `humanReadablePath`, `title`, `isNullable`, `isPrivate`, `isDeactivated`, `isMany`, `metadata: {}`, `type`), so the summary counts essays and states no maximum.
- **Left: a form edited without a change to the posting's text** is seen the next time the text changes (the stored form is reused while the text is unchanged). A periodic re-read would need a read time on the summary and an event each time it moves.
- **Left: the keyword classification** (`internal/applyform`) reads the employer's English question labels; a label in another language is counted but not flagged, so it shows less, never more. Only `Boolean`, `ValueSelect` and `MultiValueSelect` fields were seen live for gates; `MultiValueSelect` is treated like `ValueSelect` and was not observed.
- **Left: the GraphQL endpoint takes one top-level field per request** ("exceeding maximum 1"), so forms cannot be batched; the per-posting request is the floor.

## US postings first (`--us-first`, `advance_us_first`, 2026-10-28)

- **Built (a2479b6).** The advance phase can order US postings first (`location.InUS`, adapter `jobview.InUS`); the pending summary and `status --json` carry US counts. It only orders.
- **Fixed: a replaced binary and a new run-request field** (0f51295). `serveRunRequest` used to strict-decode `request.json` before checking whether its own binary was replaced, so an older daemon dropped a request carrying a field it did not know (`us_first`) as corrupt. It now checks first: the daemon restarts and the request waits, unclaimed, for the new one.
- **Left: `status` from another build of vani.** `vani status` run from a binary other than the daemon's (a scratch `go build`) reports a live daemon as "gone (it did not exit cleanly)", because the pid check compares executables. Read daemon state with the installed binary (`/Applications/Vani Apply.app/Contents/Helpers/vani`).
- **Built: company/location selection for a run** (abc24a1). `--company`, `--state`, `--area`, `--remote` and `--or-remote` select through `AdvancePlan.Select`, and `--us-first` orders within that selection.
- **Left: the escalation tier's spend is missing from the run record.** Run 20261029T003622.085Z-56538 (5,000 postings, `--us-first`) recorded `backend_stats.escalate.cost_usd: 0` for 1,648 calls, while the `anthropic` daily cap in `status --json` went from $0 to $12.18 over that run (d1-ultra: $0.28). An agent sizing a run from `runs show` underestimates its cost about 40 times. Price from the `backends` spend delta in `status --json` until the record carries the escalation cost.

## Skip-and-count bad rows: which listings convert (2026-11-13)

A listing row that cannot be read is skipped and counted through `srcutil.Rows` (bound `srcutil.MaxGone`: one row or a tenth of the listing, whichever is larger); the board then reports a short listing and its stored postings are held, not aged. Converted, each in the shared `rowstest` contract: greenhouse, lever, ashby (main path), gem, pinpoint, atlassian, hibob, recruitee, personio, breezy, feed, amazon, deshaw, ibm, hirehive, teamtailor, tiktok, jibe, google.

- **google converts.** `decodeResults` checks the page total against the raw row count (`ErrTruncated`) before any row is decoded, so a row that fails to decode is still one the page sent and the truncation cross-check is unchanged (`TestSkippedRowsDoNotHideATruncatedPage`). A whole-payload decode failure (no ds:1 block, wrong top-level types) still fails the board.
- **hirehive, tiktok, jibe keep their own read counts.** A skipped row counts as a row the board sent, so hirehive's `meta.total_items` check and the tiktok and jibe read-count checks still fail a listing that is short of its own total. A repeated id and an id that fails its pattern remain board failures: they mean the paging or the layout moved, not that one row is bad.
- **deshaw:** an empty result after a skipped row is a short listing, not the "no active postings" wrong-page failure.
- **Not converted, because they fail on a per-row detail request, which is a different failure from a bad row:** workable (per-job detail), bamboohr (per-job detail), apple and eightfold (per-row detail requests; accepted as is), avature, workday, smartrecruiters and oraclehcm (they relocate a reused row from its listing row and read a detail per posting), and Ashby's GraphQL fallback `listJobBoard`.
- **workable's detail step is the shared one (2026-11-17).** Its details run through `srcutil.PlanDetails`/`DetailStep` like smartrecruiters' (stored rows reused, at most `workable.MaxDetails` requests a board a run, `Options.Unusable` wired). It still fails the board on a real row error (a detail that names another posting, an unreadable field, an unstorable row). A detail that answers 404 under a widget that answered (the job closed after it was listed) is now left out, bounded by `srcutil.MaxGone`, as the other detail adapters do; it used to fail the board. A transient miss is left for a later run (`DetailMisses`).
- **Not converted, accepted as is:** rippling and talentbrew.
- **Not converted: page.** Each posting there comes from its own fetched page or link, so a failure is a fetch or a link-pattern failure on one URL, not a malformed row in one listing payload.

## PR #550 review round 3 (2026-12-14): open

Recorded instead of a fourth fix round (bot-loop stop rule). Each is a real, small issue in code new in #550.
- **Onboarding "verify boards" fetch needs a model key it never uses** (`OnboardingWizardSheet.swift:312`, `ManualRun.swift:342`): with no daemon, `llm.provider=gemini` and no AI Studio key, `ManualRunLauncher.start` prepares the runner with `usesModel=true` and fails before listing. Fix: prepare with `usesModel: !options.listOnly`, with a test.
- **Wizard board writes can hit a different config than the one shown** (`AppModel.swift:194`): `boardWriteClient()` reads saved settings at use time while the wizard shows the cached `jobsClient`. If the saved paths differ from the displayed ones, reload the wizard before allowing writes (keep the refusal when settings can't be read).
- **Reset Link override outlives a reconnection** (`extension/src/store.ts:623`): `vaniBankHomeReset` stays set after the Mac app answers again; if `recordHome()` then fails to persist, a later worker restart plus Mac outage reports storage mode "browser" instead of "Mac bank unavailable". Retire the override when native ownership resumes, and report a failed persist.

## PR #587 review (2026-12-15): open, owner decision

- **Manual-triage store and older binaries.** With `decide.domain_fit` on, a reading can carry a fifth `domain_fit` slot (#573). An older binary's reader rejects the slot and treats the whole store as corrupt. The store already assumes app, helper and daemon are installed together, and the flag is off in the live config, so nothing breaks today. Before turning `decide.domain_fit` on, pick one: a separate store for domain_fit readings, or a strip/downgrade command.
- About 21 smaller CodeRabbit comments on #587 (`cooldown.json` writers, relevance-gate hygiene, resume Retry) were not addressed in that PR (bot-loop rule); see the PR's review body.
- **Workday wrap drops a recovered stub row** (`internal/sources/workday/crawl.go`, CodeRabbit round 3 on #587): page 1 `[stub,B..T]` with total 20, then offset 20 returns `[X,B..T]`. `sameFirstPage` accepts the filled stub slot as a wrap and the loop breaks before `add`, so the run lists 19 postings with `Short=1` and X is unseen until a later run (`Short` keeps absence aging off, so nothing is lost). Fix: add the wrapped page's non-stub, not-yet-collected rows before ending the walk, keeping dedup and the posting limit; update `stub_test.go` (the recovered-stub case).
- **Go 1.27.5 needed for GO-2026-7052** (the `security` workflow added in #587 fails on it): a standard-library http2 advisory reached through `egress.Client.Do`, `egress.Start` and `semantic.startAll`; fixed in go1.27.5. `go.mod`, `decide/go.mod` and `rkb/go.mod` declare 1.27.4, and the local go.work at 1.27.4 no longer builds against Manvi (which needs 1.27.5). Bumping the go line in all three modules, CI `setup-go`, and go.work is an owner decision under CLAUDE.md.

## PR #588 review (2026-12-15): open, owner decision

- **Dedup replay can't see a URL two employers share** (`internal/eval/deduppairs.go`, `ReplayDedupPair`): production won't fold a board copy by a link that two open employer postings share, but the replay sees only the pair, so it can call such a pair a duplicate. A fix needs the snapshot schema to carry that evidence. The limit is documented on `ReplayDedupPair`.
- **Dedup labels can outlive their snapshots**: one missing snapshot fails the whole `vani eval dedup score`, even for a skipped pair, and a redraw doesn't rewrite the snapshots of pairs already labelled (e.g. an external `--labels` dir reused after a jobs wipe). Pick a recovery contract: rewrite on redraw, tolerate missing snapshots for skipped pairs, or keep snapshots next to `--labels`.
- With 2 or more resamples, a rate that is defined on the full sample but undefined in every resample shows its point value as the interval. This needs a new field on the metric type.

## PR #608 review (2026-12-15): open, owner decision

- **Fill-report drop count can be sent twice** (`extension/src/store.ts`): if the extension worker stops after the Mac app accepted a report but before the stored count is cleared, the next worker sends the same count again and the total is inflated. A fix needs an idempotent acknowledgement (batch id or sequence) in the fill-report contract (TS, Swift, Go and the vectors). The window is one short session write; before #608 the count was lost on every restart instead.
- **Audit single-key shortcuts** (#592, not taken): an off switch for WCAG 2.1.4 would keep single keys as the default and avoid ⌘M (Minimize).
- **#600's offline coverage worth re-proposing** without the live-model workflow: prefilter-drop and closed-posting cases against the existing gate, without the `expected_false_drop` allowlist.
- **#598's 66-pair synthetic corpus** could be folded into `TestNearDupFixtureEval` and the replay harness.
- **Go 1.27.5**: the `security` workflow's govulncheck stays red on GO-2026-7052 until the go line moves (see "PR #587 review").
- **Exact-identity fold on a first-word-only company match** (`internal/pipeline/neardup.go`, CodeRabbit round 3 on #608): Require employer evidence for first-word-only company matches. The newly admitted `pg`/`pg` path can fold jobs from different employers. For example, use an Acme Health employer page and an Acme Energy LinkedIn scrape with title `Platform Engineer`, location `Austin, TX`, and URL parameter `req_id=R-4242`. `relatedCompany` accepts the shared first word. `reqTitleAgrees` accepts the identical title. This branch then produces an exact match without comparing descriptions. With default protection options, the LinkedIn record becomes `Duplicate` (internal/pipeline/neardup.go:1286-1301,1637-1639). The PR merge base rejected this pair because both keys use `pg`. Require stronger employer-identity evidence for first-word-only matches. Keep genuine company aliases eligible. Based on learnings, requisition IDs are employer-scoped; a shared first word and matching title do not establish em

## PR #611 review (2026-12-15): open

- **(Resolved by the #675 port on integ22/k-eval: a step-less reviewable label counts toward the step of the observed field it matches.)** **Autofill eval: a step-less label can hide a skipped step-2 review** (`internal/autofill/eval/runner.go`, CodeRabbit round 2 on #611): A step-less label can hide a skipped step-2 review. `stepReviewDiagnostics` counts reviewable labels for a step only when `l.Step == step`. `matchObserved` matches a label with no step to an observed field in any step. A label with no step can therefore score a step-2 field while leaving step 2 unreviewed. The gate then records `step_not_reviewed`, which does not block, instead of `step_request_missing`. The recall floors do not detect the skipped review. The committed multi-step fixtures reject step-less labels in `extension/test/fixtures-guardrail.test.ts`. The gap applies to labels that bypass that check, such as a `FixturesDir` that the guardrail does not scan. Count an unstepped reviewable label toward the step of the observed field it matches. Use the same match rule as `matchObserve
- **#610 diagnostics, if wanted, need a redesign:** opt-in per capture, a structure-only snapshot scrubbed at capture time, and the turned-off-sites list read fresh.
- **Jarvis city/country as identifying** in the extension: still an owner call (#609 would have flipped the pinned test from 14c58eac).
- **#607's effect on the live ledger** (empty-description postings leave the Unsure section and lose the 0.85 penalty) is unmeasured; check the next digest.

## PR #636 review (batch 17, Stitch #612-#634)

Open after two fix rounds; each needs a design call or a contract change:
- `watchlist discover --profile` folds mirror boards without employer evidence (`internal/discover` merge, moved from `freehire.foldMirrors`). Main already did this, and Stone's two boards rely on it. Owner: require employer evidence or keep it?
- Himalayas: later searches still run after a partial 429. Stopping them needs a typed stop cause in `discover.ProviderResult` (contract change).
- `discoverprofile`: direct vs mirror provider attribution is per board group, and the same posting is counted once per provider (needs a cross-provider posting identity).
- `neardup_widen`: a crowded ("wide") key still hides skipped related names; marking it skipped broke #623's cut-title folds. Round 3 runs related recovery for it without marking it skipped (see below); the cut-title question stays open.
- Opt-in resume reuse text still says "shared Workday key/resume" and can now appear for a LinkedIn search binding (TS and Swift strings plus pinned tests).
- `CoverLetterModel` export/delete looks up `job.key` rather than the URL keys letters are saved under. This predates the PR.
- A Swift CoverStore fallback for LinkedIn legacy keys would need a native-protocol field; the extension's second lookup covers it for now.
- #627 (untrusted framing in `decide/jev`): if wanted, return it as an opt-in flag with `llmbackend`'s `Unmark` moved into `decide` as the single copy. Owner decision.

### PR #636 review round 3

Left open (last fix round):
- Resume save retires the route key with an unconditional `resumeDelete` after binding the posting key (`extension/src/resume.ts` `runResume` default branch). With LinkedIn's fold that is now a cross-key delete: a second client that binds a different PDF under the route key between the two calls loses it. Making it safe needs a conditional delete (expected sha256 or pickedAt) in the native protocol (`macos/Sources/VaniApplyKit/NativeProtocol.swift` `resumeDelete` takes only `key`), TS and Swift together: a contract change.
- `watchlist discover --profile` mirror rule: still the owner decision in the list above (CodeRabbit agreed it predates the shared merge).
- Cut-title folds and squash hits: a crowded key passed over after a squash hit now runs related recovery when the squash candidate fails (`relatedScan`'s squashWide), but still does not block a cut-title fold (`neardup.go` cut-title gate reads `relSkipped` only), as #623 pinned. Whether a cut-title fold should wait for it is open.

### PR #636 review round 4 (bot-loop stop; not fixed)
- Popup Remove cannot delete a LinkedIn resume found through the legacy slug fallback; keep the verified lookup URL for removal (`extension/src/resume.ts`).
- `Dallas-Fort Worth, US-TX-Dallas-Fort Worth HQ`: the hyphenated-state match returns "dallas" before the note-aware longer name, so TX is not attached (`internal/location/options.go`).
- Mixed app versions sharing one native store: a pre-fold client's newer LinkedIn selection can be erased by cleanup or shadowed by the canonical key, and an interrupted two-key Remove can let an older PDF resurface. Needs a version-checked native delete or a multi-key removal (native protocol change, TS and Swift).
- Cover letters the old Mac app saved only under a shared LinkedIn search/collections key are no longer found (the shared fallback is refused on purpose).

### PR #636 late review (via #637)

CodeRabbit reviewed #637 against the pre-#636 base, so it re-read #636's code. Still valid on main c9c0c136, not fixed (bot-loop stop):
- `resumeoffer.ts` `runAttach`: a frame timeout (`timedOut` from `background.ts` ~1823) is reported as "was not attached", though the frame may have attached it after the 20 s budget; say it could not be confirmed and ask the person to check the form.
- `resumeoffer` Retry re-attaches with `overwrite: true` (`content.ts` ~3318), so a file the person picked after the first attempt is replaced; retry without overwrite or check the input still holds the first attempt's state.
- Fixed by the #674 port (integ22/k-mix): `readWidgetValue` reads the wrapper's shown selection before the typed query; a labelled wrapper around `<input type=search aria-label=Search>` is classified by the wrapper; `isMultiWidget`/`valueScope` walk up to the promoted input's own wrapper; the tracker indexes a wrapper that owns one field and resolves a popup claimed by nested parts of one widget.
- `fill.driveCombo` `giveUp`: restoring the earlier search text compares strings only, so a person's paste equal to Fill's query is undone (`fill.ts` ~621); check the person-edit sequence instead.
- `fill.runMultiPart`: when a later split-date or split-phone part fails after a typed combobox part was selected, that part is not restored and the result carries no `mutated`/Undo record (`fill.ts` ~1584-1653).
- `fill.fillSplitDate`/`fillSplitPhone`: `driveCombo` gets no `edited` guard, so a person's edit during the open wait can be typed over and reported `has_value` (`fill.ts` ~548-556, ~1734, ~1857).
- `fill.driveCombo`: the retry-open reads the wrapper's `aria-expanded` but clicks only the promoted input (`fill.ts` ~637-641); add one bounded wrapper click.
- `frames.ts` `fillProbe` (~545): a frame holding another fill's claim answers `active:false`, and the background settles it out of the lease; report a held claim separately from the fill-ID match.
- `store.loadSessionVaultKey` rechecks only the generation (~335), not `keyRevoked`, so a key revoked while session removal fails can be cached again.
- `store.clearLocal` removes `HOME_RESET_KEY` in the same loop as `MERGED_KEY`/`HOME_KEY` (~805-809); if the digest removal fails the Mac app becomes owner again. Remove the reset marker last, only after the link evidence is gone.
- `discover.ExtractBoard`: `ExcludeATS` is checked only on the plain-URL path, not the source-spec/DiscoverFromURL/ExternalID paths (`internal/discover/extract.go` ~104-128). Latent: no caller sets both today.
- `discover.SetBoardSearches` clears the URL-derived search (Amazon `base_query`) even when no or invalid terms are given, so the board fails `ValidBoard`; `merge.board`'s nil fallback then keeps a zero Board (`extract.go` ~145, `merge.go` ~327-329).
- `himalayasCredentials`/`modelKey`: the Keychain read uses `context.Background()` with the 60 s cap, ignoring the discovery deadline, and caches a failure for the run (`cmd/vani/keychain.go` ~124-126).
- `discover.Merge`: folding a mirror appends its providers after the keeper's, breaking the documented encounter order of `MergedBoard.Providers` (`internal/discover/merge.go` ~213-216).
- `neardupworked.carryOver` copies the copy's reading from the run's snapshot through `SetIfNoCurrent` (destination check only); a newer reading the owner saves on the copy mid-run is not carried before the copy folds (`cmd/vani/neardupworked.go` ~495-540).
- Tests: `himalayas/provider_test.go` (~173-206) checks error text only, not `errors.Is` for `ErrRateLimited`/`ErrAuth`/`ErrBadCredentials`; `fillreentry-deadframe.test.ts` (~713-716) sleeps 10 ms instead of awaiting `fillSettled` and asserting the lease is gone; `wrappercombo.test.ts` (~201) names disabled inputs but has no disabled fixture.

## PR #637 review (Stitch #635 eval harness), recorded after merge
- *(Resolved by the #675 port on integ22/k-eval: Stage 2 and Stage 3 fail on any failed `/similar` call (`requireSimilarCallsOk`); `postLoopbackJson` keeps the status and raw text of a non-JSON error; the three stages run as separate passes with their own banks, so Review's answers never reach the embedding pass. The first three items below are kept for the record.)*
- Stage 2 can score a Fill whose `/similar` call failed: the extension falls back to deterministic matches and Fill still succeeds, so the scorecard can credit embeddings that were not used. The runner should read the similarity outcome and fail the stage (`extension/test/eval-runner.ts`).
- `postLoopbackJson` with `parseErrorBody` loses the HTTP status when a bridge error body is not JSON (e.g. a plain-text replay failure), so the caller reports the Mac app as unreachable (`extension/test/loopback-post.ts`).
- Multi-step harness: Review's applied answers are saved to the bank used by the next step's embedding-only Fill, so a later step can credit Stage 2 for a result that depended on Review. This is a measurement issue only.
- The bridge trusts the local machine, not the harness process: any local process can call it while it runs. It is test-only and loopback-bound.
- The stale manual reading taken over by a repaired employer survivor (PR #636 late review) is still open.

### PR #660 review (batch 19, Stitch #639-#659): not fixed

- **Reading store vs ledger ordering during revival carryover.** In cmd/vani/neardupworked.go, Reconcile copies the reading to the survivor under the store lock (with `manualtriage.TransferIfSourceUnchanged`), but commits the ledger fold afterwards. Between those two steps the owner can save a new reading on the folded posting's key, and it would stay there while the survivor ranks on the older copy. Closing this needs a pending-transfer marker in the manual-triage store (a schema change), holding the store lock across the ledger commit, or making `vani triage` refuse or redirect writes to a folded key. Owner decision needed.
- **#647's location parser half** (country/state prefixes in `internal/location.Parse`) was not ported, because Parse feeds the digest, exclude rules, pay and jobview. It should come as its own PR with tests for those callers.
- **Long shared preamble in `containment()`** on the board-onto-employer and related-company paths. #652's full-text confirm covers only the near-dup similarity path. A board copy of employer posting A can still fold onto B when both share a preamble over 4 KiB. Fixing it costs true folds where boards truncate long text, so it needs live-ledger evidence first.

### PR #660 review round 3 (bot-loop stop; not fixed)

- **expyears: a company-history figure with "+" counts as a requirement.** In "20+ years in business. 5+ years of Go.", `requirementShape` treats "20+" as a requirement, so it skips the experience-word check and keeps 20, and `BelowStaff` loses the senior reading. Exempting "in business" wholesale is wrong, because the same cue appears in real asks ("5+ years in business analysis"). The fix needs a narrower longevity grammar (CodeRabbit 4940002269).
- **expyears: a range with tabs around "to".** `figure` accepts "8\tto\t10 years", but the range-shape check only matches spaces, so the longevity filter drops 8. Normalise whitespace before the shape check, or reuse `figure`'s range grammar; add paired tests (CodeRabbit 4940002276).

### PR #672 review (batch 20): owner decisions

- **Regional ZipRecruiter URLs** (ziprecruiter.ca and similar) map to a board with no country filter, as ported from #662 and pinned by tests. The options are to carry the country, refuse those URLs, or keep the mapping (CodeRabbit 4940530931).
- **ZipRecruiter quarantine on a search 403/429.** Since #666, a 403 or 429 from search quarantines the adapter until a verify passes, the same as an error on the opening handshake. A transient 429 can therefore stop ZipRecruiter until someone runs `vani source verify`. The choice is between keeping this, or a timed cooldown for 429 only (CodeRabbit review architecture finding).

### PR #672 review round 2 (bot-loop stop; not fixed)

- **Targeted Submit reads a frame's registration number after `formFrames` returned** (extension/src/background.ts). A frame that re-registers in between is asked with a form flag that no longer applies. Bind Submit to the registration that supplied the flag (CodeRabbit 4940967746).
- **resolve hides a robots redirect error** (internal/sources/resolve/resolve.go). When a redirected page's robots.txt also redirects, the `OffHostRedirectError` is wrapped in a page-hop error, which hides the policy target and resets `Robots`. Return an existing `OffHostRedirectError` unchanged (CodeRabbit 4940967756).

### Stitch eval batch (#675-#686, lane integ22/k-eval): open items

- **Autofill eval baseline is not wired.** `--baseline`/`--max-recall-drop` and `CompareBaseline` landed (#681), but its committed scorecard snapshot was left out because the 12-portal corpus (#686) relabels every portal. Regenerate `extension/test/fixtures/eval-baseline-scorecard.json` from the integration branch's `autofill-eval-scorecard` CI artifact and add `--baseline` to `extension-ci.yml` in the same change.
- **`--live-rework` asks the model twice per portal**: once through the bridge while the browser runs (what Apply writes) and again in Go scoring (`EvaluateAll` with the live asker). The scored proposals can differ from the applied ones and the spend doubles. Record the bridge's replies and score them as a replay.
- **`--live-rework` and the extension's 60 s loopback deadline**: fixed (PR #687 review, CodeRabbit 4941893119). `cmd/autofill-eval` passes the turn budget to `eval-runner.ts` (`--rework-turn-ms`), which stretches the `/autofill` post deadline (`live-bg.ts`) and the Review-preview wait to cover it (`reviewDeadlines`); replay keeps the defaults.
- **Nightly live LLM evals (#683)** were not landed: they add a scheduled workflow that spends from provider API keys held as repository secrets. Owner decision.

### PR #687 review (batch 22): owner decisions, not fixed

- **The autofill eval bridge does not authenticate the browser worker.** It is loopback-only, but any local process can post to it during an eval run. Adding a per-run token is a security change and needs owner approval.
- **Antigravity's web search can send eval content to Google.** This is a provider choice that predates PR #687; owner decision.
- **Live rework asks the model twice per portal**, and the score is not taken from the reply the browser applied. Fixing it needs a change to the eval payload contract. CI refuses live mode.
- **Jibe save-search race.** A concurrent save that lands between the conflict check and the config update still reports "exists". A separate "conflict" ingest status would change the ingest wire.

### PR #707 review (batch 23): owner decisions, not fixed

- **Popup "Track in Vani" can mix a child frame's job with the tab's URL and title** (extension/src/popup.ts). The scan may pick a job from an iframe, while the URL and title are read from the tab. Fixing it means adding the frame's document URL to the scan reply and `JobInfo`, and choosing what happens when the two URLs differ: drop the description and location, or refuse to Track.
- **#676 (recruiting hosts `*.taleo.net`, `*.rippling-ats.com` in the manifest)** is held. It widens extension host access.
- **#697's Mac App Store Safari bundle and version.json sync** were not taken.
- **#701 dock avoidance** could come back with A/B numbers, keeping the attribute and scroll checks.

### PR #707 review round 2 (late; not fixed)

- **`ownPlaceSpan` lets a state code take the following city** (internal/location/options.go, CodeRabbit 4949635807). When no city precedes a state code, the span stops before the following city, so "WA, Perth" keeps WA as a US state and "SA, Adelaide, Australia" keeps SA as Saudi Arabia.

### Batch 24 owner decisions

- **#705's Swift bank-identifying-words export, its Go loader and the extension scrub layer** were not ported. The owner declined this shape before, in #286, #574 and #609. The Go URL scrub on `vani jobs ingest` was ported.
- **#706's strict lint workflow** was not taken. It adds eslint, @eslint/js, typescript-eslint and a second TypeScript as npm devDependencies, and installs golangci-lint, shellcheck and SwiftLint. It needs owner approval. Only its dead-code deletions were taken.

### PR #708 review: job links are refused, not rewritten (resolves the round-1 owner decision)

- **Resolved: an unmarked posting stored before the ingest URL scrub can no longer get a twin.** Round 2 removed the class. A job link whose scrub would change its canonical URL (a credential-named parameter, or one whose value names the owner or holds a contact) is refused at its index with a reason. It is never rewritten, so every queued job is keyed by its link as sent. The marks re-key guard (`refuseRekeyedMarked`) is deleted. Its races (the marks read before publication, other session values, the saved-board token) cannot happen now.
- **Cost, accepted:** a link that carries such a parameter is no longer ingested. A posting folded before PR #708 from that link does not get its last-seen time refreshed by a re-sighting through the extension. Its board's own listing still refreshes it.
- **Watch:** the ZipRecruiter API's `job-redirect?match_token=...` links carry a credential-named parameter. `match_token` changes on every call, so it is not a stable posting id (internal/sources/ziprecruiter/ziprecruiter.go:28). Browser ingest of such a link is refused. Before PR #708 it was keyed by the token and split on every sighting. Round 1 dropped the token, which collapsed every redirect into one key. No extension fixture or test vector carries one. Its browser job links were not checked live.

### PR #708 review round 4 (after the review stop rule; not fixed)

All seven are in `cmd/vani/jobsingest.go` (the ingest URL scrub and the raw-page board lookup) and its tests. They are minor; none leaks owner data.

- `TestIngest…` ambiguous-board refusal asserts the ledger, not the inbox: compare `spooled()` before and after, as the oversized-page test does. (CodeRabbit 4952580330)
- The saved-board lookup from the raw page URL reads the watchlist before owner-identity load; a concurrent `watchlist remove --keep-postings` can still be matched. Resolve from a fresh watchlist and keep that decision valid through inbox publication. (CodeRabbit 4952580342)
- A legacy board saved with a credential param (`?q=engineer&user_id=7`) plus a clean board (`?q=engineer`): a repeat of the legacy URL should count all raw matches and refuse when more than one board qualifies, instead of folding under the clean board. (CodeRabbit 4952580349)
- Board matching compares decoded paths, so `/search/a%2Fb` and `/search/a/b` match; compare escaped paths (the pg adapter keeps the distinction). (CodeRabbit 4952580354)
- Board matching tests query-value membership, so repeated values in a different order or count match; compare ordered value slices for non-tracking keys. (CodeRabbit 4952580367)
- A malformed second pair for the same key can mark a clean pair (`team=eng`) for removal and reject the job; apply raw owner checks only to pairs the query parser accepts. (CodeRabbit 4952580386)
- Save-search refusal on a scrub cut should depend on what the selected adapter keeps (Workday ignores `location`), not on any cut parameter. (CodeRabbit 4952580409)
