package ledger

// Annotation keys shared by the pipeline (writer) and the digest (reader).
// One definition, so the two cannot drift apart.
const (
	// AnnRank is the digest's sort key. DevPrism reports no aggregate score,
	// so the rank is the gap coverage percentage until a better definition
	// exists; keep the two keys separate so that can change in one place.
	AnnRank = "rank"
	// AnnCoverage is DevPrism resume_gap_analysis coveragePercentage.
	AnnCoverage = "gap.coverage_pct"
	// EmployerRankBoost is added to the rank (must-have coverage, 0-100) of a
	// posting at a preferred employer: enough to lift it over a near-equal
	// match, not over a much better one. A rank at least this far above
	// AnnCoverage is how readers see the boost was applied.
	EmployerRankBoost = 10.0
	// AnnMissing lists must-have requirements DevPrism found missing or weak
	// ("a; b; c (weak)"). JD-derived, so untrusted text.
	AnnMissing = "gap.missing"
	// AnnBlocks is how many knowledge-base blocks DevPrism selected.
	AnnBlocks = "score.blocks"
	// AnnExplanation is the "why this role" note: reasons picked from the catalog
	// (internal/decide/jdreasons), each with its probability.
	AnnExplanation = "explanation"
	// AnnTriagePrefix prefixes triage slot values ("triage.<slot>"), their
	// readings ("triage.<slot>.reading"), the backend that answered each
	// ("triage.<slot>.backend") and the unsure reason ("triage.unsure").
	AnnTriagePrefix = "triage."
	// Suffixes appended to "triage.<slot>". Calibration keys (.p, .lappi_score)
	// are persisted at full float64 precision so DropPolicy can re-evaluate
	// stored readings through answerFromAnnotations; shadow keys are never read
	// by DropPolicy.
	//
	// AnnTriageSuffixP is the OpenRouter decision model's probability of the
	// chosen label.
	AnnTriageSuffixP = ".p"
	// AnnTriageSuffixLappiScore is Lappi's top-two probability margin.
	AnnTriageSuffixLappiScore = ".lappi_score"
	// AnnTriageSuffixShadow is the shadow backend's value when it answered.
	AnnTriageSuffixShadow = ".shadow"
	// AnnTriageSuffixShadowReading and AnnTriageSuffixShadowBackend are the
	// shadow's reading (whatever it was) and its backend name, written
	// whenever a shadow was asked. They are the promotion verdict's
	// denominator: how often the shadow was asked, not only when it answered.
	AnnTriageSuffixShadowReading = ".shadow_reading"
	AnnTriageSuffixShadowBackend = ".shadow_backend"
	// AnnTriageSuffixShadowModel is the model id that made the shadow reading,
	// written when the shadow tier names it (the escalation tier tags each
	// reading with llm.triage_model as it was that run).
	AnnTriageSuffixShadowModel = ".shadow_model"
	// AnnTriageSuffixShadowMode records the conditioning mode under which a
	// shadow reading was collected (e.g. "drop_candidates"), so eval reports
	// can separate conditioned subsets from uniform shadow samples on read.
	AnnTriageSuffixShadowMode = ".shadow_mode"
	// AnnTriageCacheSkip marks a triage reading that must not be seeded into
	// ReadCache on future runs (for example when escalate.max_per_run was
	// exhausted and an un-escalated primary reading was kept). It starts with
	// AnnTriagePrefix so a fresh triage forgets it automatically.
	AnnTriageCacheSkip = AnnTriagePrefix + "cache_skip"
	// AnnTriageSuffixDisagree is "true" when primary and shadow both answered
	// and chose different values.
	AnnTriageSuffixDisagree = ".disagree"
	// AnnTriageSuffixReading and AnnTriageSuffixBackend are the slot's reading
	// and the backend whose reading it is.
	AnnTriageSuffixReading = ".reading"
	AnnTriageSuffixBackend = ".backend"
	// AnnTriageSuffixReason is the typed NotAskedReason persisted for a
	// structural NotAsked slot (such as "no_route", "task_not_trained",
	// "no_backend", "slot_filtered" or "not_served"), written under
	// "triage.<slot>.reason" so partial-outage detection, Unread, and ReadCache
	// preserve structural skips across ledger round-trips. Because the key
	// starts with AnnTriagePrefix, re-triage and reopenEvent forget it
	// automatically.
	AnnTriageSuffixReason = ".reason"
	// AnnTriageInheritedFrom is the key of the posting whose triage reading this
	// posting copied instead of asking a backend. A copy is not a second
	// observation: the evaluation leaves it out of every count.
	AnnTriageInheritedFrom = AnnTriagePrefix + "inherited_from"
	// AnnTriageUnsure is the unsure reason ("triage.unsure").
	AnnTriageUnsure = "triage.unsure"
	// AnnTriagePartialOutage lists the comma-separated, sorted slot names whose
	// reading was an outage (Unavailable or NotAsked) when at least one other
	// slot had a non-outage reading ("triage.partial_outage"). It starts with
	// AnnTriagePrefix, so a clean re-triage or reopen forgets it automatically.
	AnnTriagePartialOutage = AnnTriagePrefix + "partial_outage"
	// AnnTriageEscalationCapped marks a triage reading whose escalation
	// candidate slots were partially or wholly skipped because max_per_run was
	// reached ("triage.escalation_capped"). ReadCache refuses to inherit from a
	// capped record so later runs can escalate matching postings. Because it
	// starts with AnnTriagePrefix, re-triage and reopen forget it automatically.
	AnnTriageEscalationCapped = AnnTriagePrefix + "escalation_capped"
	// AnnTriageKept holds the score a posting had when its description changed
	// in a near-identical way and its triage was kept ("triage.kept_across_edit").
	// It starts with AnnTriagePrefix, so the next real change forgets it.
	AnnTriageKept = "triage.kept_across_edit"
	// AnnTriageKeptEdits counts the consecutive kept edits since the triage last
	// read the text; AnnTriageBasisHash is the description hash of the version
	// it read. Both start with AnnTriagePrefix, so a re-ask forgets them.
	AnnTriageKeptEdits = "triage.kept_edits"
	AnnTriageBasisHash = "triage.basis_hash"
	// AnnTriageDescSHA256, AnnTriageTitleSHA256 and AnnTriageLocationSHA256
	// bind a triage reading to its text: posting.RawSHA256 of the raw
	// description, title and location the backends were asked about (the
	// teacher store's text_sha256 is the same hash of the description; the
	// normalised AnnDescHash and AnnTriageBasisHash are not). Written only on
	// the event of a triage that asked the backends, primary and in-line shadow
	// alike, never on a copied reading or a title or exclusion drop. They start
	// with AnnTriagePrefix, so the next triage forgets them.
	AnnTriageDescSHA256     = AnnTriagePrefix + "desc_sha256"
	AnnTriageTitleSHA256    = AnnTriagePrefix + "title_sha256"
	AnnTriageLocationSHA256 = AnnTriagePrefix + "location_sha256"
	// AnnTriageShadowDescSHA256, AnnTriageShadowTitleSHA256 and
	// AnnTriageShadowLocationSHA256 are the same binding for shadow readings
	// recorded after the triage (the escalation backfill), which may have read a
	// later version of the posting than the primary did.
	AnnTriageShadowDescSHA256     = AnnTriagePrefix + "shadow_desc_sha256"
	AnnTriageShadowTitleSHA256    = AnnTriagePrefix + "shadow_title_sha256"
	AnnTriageShadowLocationSHA256 = AnnTriagePrefix + "shadow_location_sha256"
	// AnnLCA is the sponsorship-history badge from DOL LCA data. A badge, never
	// a filter: no engine rule reads it.
	AnnLCA = "lca.badge"
	// AnnEmployer is the employer-attribute badge from public lists (IRS
	// exempt organizations, IPEDS): "likely non-profit ...". A badge, never a
	// filter and never a legal determination.
	AnnEmployer = "employer.badge"
	// AnnDescHash is the normalised description hash used for change detection.
	AnnDescHash = "desc_hash"
	// AnnScrapeSeenAt is the legacy annotation that stamped a scraped posting's
	// latest sighting before Event.SeenAt / Record.LastSeenAt existed. Kept so
	// replay seeds Record.LastSeenAt from existing JSONL ledgers.
	AnnScrapeSeenAt = "scrape_seen_at"
	// AnnCategory is the job category folder / career track classification.
	AnnCategory = "category"
)

const (
	// AnnCoverageUnknown marks a scored posting whose coverage is unknown and
	// says why. It stops the score stage and Rescore from asking again.
	AnnCoverageUnknown = "gap.coverage_unknown"
	// CoverageNoMustHaves is AnnCoverageUnknown's value when DevPrism found no
	// must-have requirement in the JD.
	CoverageNoMustHaves = "no_must_haves"
)

// CoverageUnknown reports whether r carries the coverage-unknown marker: it
// was scored, but DevPrism found no must-have in the JD, so its coverage is 0
// of 0 and is recorded as unknown, not as a measured zero. The one owner of
// this predicate; pipeline, digest and the rescore command all call it.
func CoverageUnknown(r Record) bool {
	return r.Annotations[AnnCoverageUnknown] != ""
}
