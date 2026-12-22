import Foundation
import Observation
import VaniApplyKit

/// State for the Jobs tab. Every read and write is a `vani jobs` call off the
/// main thread; list, stats, gaps and show go to the resident `vani jobs serve`
/// when it can answer (a warm list is about a third of a second of CPU on the
/// owner's ledger), else to the command (about 2 s; docs/JOBS_READ_MODEL_PLAN.md).
/// A mark, stage or note write patches the page from vani's reply at once
/// (`JobsPage.patched`), then re-lists quietly once the writes stop, so what a
/// patch cannot redo (ranking, the company factor, rows past the limit,
/// exclusions) is vani's own again. A list a newer one supersedes is stopped.
/// Coming to the front re-lists: no stamp of files can say a list would read the
/// same, because the ranking reads files Vani cannot name (rkb's profile).
@MainActor
@Observable
final class JobsModel {
    var view: JobView = .new {
        didSet {
            guard oldValue != view else { return }
            selection = nil
            selectedKeys = []
            // A sort still at the old view's default follows the view; one the owner
            // picked stays. Setting `sort` relists, so only one list is asked for.
            let next = JobSort.defaultSort(for: view)
            // A picked order the new view cannot offer (priority in Awaiting triage)
            // also gives way to the view's own.
            if (sort == JobSort.defaultSort(for: oldValue) || !JobSort.options(for: view).contains(sort)), sort != next {
                sort = next
            } else {
                reload()
            }
        }
    }
    var query = ""
    var sort: JobSort = JobSort.defaultSort(for: .new) {
        didSet { if oldValue != sort { reload() } }
    }
    var filter = JobFilter() {
        didSet { if oldValue != filter { reload() } }
    }
    /// The Insights pane (charts over the current selection) is open.
    var showInsights = false {
        didSet { if showInsights, !oldValue { reload() } }
    }
    /// The one open role, shown in the detail pane; nil when none is, or several are selected. Setting
    /// it selects that role alone.
    var selection: String? {
        didSet {
            if oldValue != selection {
                // The detail pane is rebuilt per job, so a note typed in it is saved here, where every
                // way the selection moves (arrow keys, a click, a mark or exclusion moving it, a view
                // change, a refresh) passes, not in the view that is about to be torn down.
                if let oldValue, noteDrafts[oldValue] != nil { Task { await commitNote(oldValue) } }
                loadDetail()
            }
            if let selection {
                if selectedKeys != [selection] { selectedKeys = [selection] }
            } else if selectedKeys.count == 1 {
                selectedKeys = []
            }
        }
    }
    /// Every selected row (⌘-click, ⇧-click). One key makes it the open role (`selection`); several
    /// show the selection pane, whose action is the batch re-triage. Mark shortcuts stay one-role.
    var selectedKeys: Set<String> = [] {
        didSet {
            guard oldValue != selectedKeys else { return }
            let single = selectedKeys.count == 1 ? selectedKeys.first : nil
            if selection != single { selection = single }
        }
    }

    /// Several rows are selected.
    var isMultiSelection: Bool { selectedKeys.count > 1 }

    /// The selected roles in list order (selected rows a reload removed are left out).
    var selectedJobs: [Job] {
        if selectedKeys.isEmpty { return [] }
        if selectedKeys.count == 1, let key = selectedKeys.first {
            return pageIndex.byKey[key].map { [$0] } ?? []
        }
        return jobs.filter { selectedKeys.contains($0.key) }
    }

    private(set) var page: JobsPage? {
        didSet {
            pageIndex = JobsPageIndex(page?.jobs ?? [])
            pageIndexRevision += 1
            page?.jobs.forEach(learnNote)
            pruneNoteBookkeeping()
        }
    }
    /// Precomputed posting groups, key lookup, duplicate-filtered slices, and scatter points for `page`.
    private(set) var pageIndex = JobsPageIndex([])
    /// Increments each time `pageIndex` is rebuilt from a `page` update.
    private(set) var pageIndexRevision = 0
    /// When `page` was last read from vani without error. While `error` is set the rows on screen are
    /// from this time, not current (`lastGoodLoad`).
    private(set) var pageLoadedAt: Date?
    /// The time the rows on screen were last read, once a refresh has failed since; nil while they
    /// are current (or there are none). A failed refresh keeps the rows, so they are never shown as
    /// current without this.
    var lastGoodLoad: Date? { page != nil && error != nil ? pageLoadedAt : nil }
    /// Distributions over the selection, loaded with the list while Insights is open.
    private(set) var stats: JobsStats?
    private(set) var statsError: String?
    /// "Skills to build" (`vani jobs gaps`) over the same selection, loaded with the stats.
    /// Display-only: nothing here reaches the list. Cleared when a reload fails, so a
    /// failure never sits under another selection's skills.
    private(set) var gaps: JobsGaps?
    private(set) var gapsError: String?
    private(set) var loading = false
    private(set) var error: String?
    /// The selected job as `vani jobs show` returned it (with its description).
    private(set) var detail: Job? {
        didSet {
            if let detail { learnNote(detail) }
            pruneNoteBookkeeping()
        }
    }
    private(set) var detailError: String?
    /// The last failed mark, stage, export, or note, shown through `FeedbackCoordinator` (or fallback alert).
    var actionError: String?
    private(set) var actionUserError: UserFacingError?
    @ObservationIgnored var actionRetry: (@MainActor () async -> Void)?
    @ObservationIgnored var feedback: FeedbackCoordinator? {
        didSet {
            retriage.feedback = feedback
            batch.feedback = feedback
            cover.feedback = feedback
        }
    }
    /// An export is being written.
    private(set) var exporting = false
    /// The workbook the last export wrote and what it holds, shown as an alert.
    var exported: (url: URL, summary: String)?

    /// The "Saved searches" section is open. It reads the watchlist when opened.
    var showSearches = false {
        didSet { if showSearches, !oldValue { reloadSearches() } }
    }
    private(set) var searches: [WatchlistEntry] = []
    /// Why the watchlist could not be read; shown in place of the list, never as an empty list.
    private(set) var searchesError: String?
    private(set) var searchesLoading = false

    private let client: () -> JobsClient
    private var searchesGeneration = 0
    private var listGeneration = 0
    /// Stops the newest list's `vani` children; set (and replaced) when a newer list supersedes it.
    /// Non-nil while that list runs.
    private var listFlag: CancelFlag?
    /// Counts writes; a reconcile waits for the writes to stop, and runs only if none came after it.
    private var reconcileGeneration = 0
    /// How long after the last write the quiet re-list starts, so a burst of writes costs one list.
    var reconcileDelay: TimeInterval = 0.5
    /// A quiet re-list (one that shows no progress) is waiting or running.
    private(set) var reconciling = false
    private var detailGeneration = 0
    /// Notes typed in the detail pane and not yet saved, by job key. A draft is dropped once it is
    /// saved or typed back to the saved note; one that could not be saved stays, and the pane
    /// shows it again when the job is reopened.
    private(set) var noteDrafts: [String: String] = [:]
    /// Whether any note draft is open (unsaved).
    var hasNoteDrafts: Bool { !noteDrafts.isEmpty }
    private var notesSaving: Set<String> = []
    /// Jobs whose draft was committed while a save of the same job was in flight; the save that is
    /// running saves the newest draft once it ends (latest wins).
    private var notesQueued: Set<String> = []
    /// The note vani holds for a job, as far as this app knows: read from the list or the detail, or
    /// confirmed by a save. Kept apart from the list, which loses a job that leaves the filter and
    /// lags behind a save in flight. A job with no entry has never been read (a blank draft for it
    /// is not a clear).
    private var confirmedNotes: [String: String] = [:]
    /// The text of the note save running for a job. A read that lands meanwhile may predate it, so
    /// it is ignored; the save's own reply settles the record.
    private var inflightNotes: [String: String] = [:]
    /// Moves whenever a note save for a job starts or ends. A read of that job (the detail) records it
    /// when it starts and, if it moved by the time the read lands, the read may predate the save, so
    /// what it holds of the note is not learned (the same rule a list read follows through
    /// `applyWrite`, which stops a list that started before a write).
    private var notesConfirmedBySave: Set<String> = []
    private var noteSaveGeneration: [String: Int] = [:]
    /// Ticks at every save start and end; `noteSaveGeneration` holds the tick of a job's latest one, so a
    /// read that began at tick T predates a save of a job when that job's generation is above T.
    private var noteSaveClock = 0
    /// Ticks below this were forgotten by `pruneNoteBookkeeping`: a read that began before it cannot tell
    /// whether it predates a save, so it learns no note.
    private var notePruneFloor = 0
    /// Set while a read that began at this tick is being shown: it learns no note of a job saved since.
    private var learnReadStart: Int?
    /// Set while a save's own reply is being placed in the detail and the page: the reply is no read of
    /// vani's state after the save, so it learns nothing (the save already settled the record).
    private var ownReplyKey: String?
    /// Jobs whose save succeeded and is still placing its reply and re-listing: a read landing meanwhile
    /// began before the save finished, so it learns nothing of that job.
    private var notesFinalizing: Set<String> = []
    /// Set while a write's reply is patched into the page: the other rows are what the page already held,
    /// not a read, so only the written job (and not for a note save's own reply) is learned.
    private var patching: (key: String, learns: Bool)?
    /// Jobs whose note a read after the save reported blank while the save's confirmation still stood:
    /// the note is neither erased nor trusted, so no draft for it is dropped as "no change" (a commit
    /// sends it, and the write's reply settles it).
    private var notesUnsettled: Set<String> = []

    /// "Re-triage with Sonnet": its state is shared by the detail pane and the row menu, and a
    /// reading made or cleared re-lists the jobs here. `retriage` builds the runner that holds the
    /// draft keys; without one (a test host) the action is not offered.
    let retriage: RetriageModel
    /// "Re-triage the selection with Sonnet": the same runner, many roles; busy for `retriage` and it
    /// for this.
    let batch: RetriageBatchModel

    /// "Build a tailored resume" and "Use for this job": the same detail pane and row menu, its own one
    /// operation at a time. A version built, revalidated or used re-shows the open posting, whose
    /// `resume` summary is what vani now reports. Without a runner (a test host) the actions are not offered.
    let resume: ResumeStudioModel
    /// Build and Use for the posting's cover letter, on the same Resume card.
    let cover: CoverLetterModel

    init(client: @escaping () -> JobsClient, retriage: (() -> RetriageClient)? = nil,
         resume: (() -> ResumeStudioClient)? = nil, cover: (() -> CoverLetterClient)? = nil,
         bankStore: @escaping () -> BankStore? = { nil }) {
        self.client = client
        self.resume = ResumeStudioModel(client: resume, bankStore: bankStore)
        self.cover = CoverLetterModel(client: cover, bankStore: bankStore)
        self.retriage = RetriageModel(client: retriage)
        self.batch = RetriageBatchModel(client: retriage.map { make in { RetriageBatchClient(runner: make().runner) } })
        self.resume.onChange = { [weak self] key in self?.reloadAfterResume(key) }
        self.resume.candidate = { [weak self] key in
            guard let self else { return nil }
            return self.detail?.key == key ? self.detail : self.pageIndex.byKey[key]
        }
        self.retriage.otherBusy = { [weak self] in self?.batch.isBusy ?? false }
        self.batch.otherBusy = { [weak self] in self?.retriage.isBusy ?? false }
        self.batch.onManualChange = { [weak self] in
            guard let self else { return }
            await refresh()
            if selection != nil { loadDetail() }
        }
        self.retriage.onManualChange = { [weak self] key in await self?.reloadAfterManualTriage(key) }
        self.retriage.candidate = { [weak self] key in
            guard let self else { return nil }
            return self.detail?.key == key ? self.detail : self.pageIndex.byKey[key]
        }
    }

    /// Re-list (the reading moves the job in the order) and re-read the open posting, so its
    /// `manual_triage` and score factors are the ones vani now reports.
    private func reloadAfterManualTriage(_ key: String) async {
        await refresh()
        if selection == key { loadDetail() }
    }

    /// Re-read the open posting after its resume changed, so its `resume` summary is the one vani reports.
    private func reloadAfterResume(_ key: String) {
        if selection == key { loadDetail() }
    }

    /// Build a tailored resume from a row or the detail: show the posting (the progress, the answer and any
    /// error appear in its detail pane) and ask vani for the cost.
    func startResume(_ job: Job) {
        guard resume.isAvailable, resume.blockedReason(for: job) == nil else { return }
        selection = job.key
        resume.start(job)
    }

    /// Open the Resume Studio window for a job (the window for a job already open is brought forward).
    /// The posting is remembered by key so the window keeps its title and its Use after the list changes.
    func openStudio(_ job: Job) {
        guard resume.isAvailable, let open = resume.openStudio else { return }
        resume.studioJobs[job.key] = job
        open(job.key)
    }

    /// Re-triage from a row or the detail: show the posting (the progress, the answer and any error
    /// appear in its detail pane) and ask vani for the cost.
    func startRetriage(_ job: Job) {
        guard retriage.blockedReason(for: job) == nil else { return }
        selection = job.key
        retriage.start(job)
    }

    /// Re-triage every selected role at once: ask vani for the cost, then confirm.
    func startBatchRetriage() {
        batch.start(selectedJobs)
    }

    /// Select the first `n` of `shown` (the rows on screen, in their order) and ask what
    /// re-triaging them would cost. One role just opens. A blocked selection stays selected
    /// and is not asked. Nothing is spent here: the batch still confirms the cost first.
    func selectTopForTriage(_ n: Int, in shown: [Job]) {
        let picked = RetriageBatchPresentation.topJobs(shown, limit: n)
        guard !picked.isEmpty else { return }
        selectedKeys = Set(picked.map(\.key))
        guard picked.count > 1, batch.isAvailable, batch.blockedReason(for: picked) == nil else { return }
        batch.start(picked)
    }

    /// Select the roles whose fit Sonnet changed in the last batch, to look them over.
    func selectChanged() {
        let keys = Set(batch.changedKeys).intersection(pageIndex.byKey.keys)
        guard !keys.isEmpty else { return }
        selectedKeys = keys
    }

    /// Ask again about the roles of the last batch that failed or were not asked.
    func retryBatch() {
        let keys = Set(batch.retryable)
        let again = jobs.filter { keys.contains($0.key) }
        batch.dismiss()
        guard !again.isEmpty else { return }
        selectedKeys = Set(again.map(\.key))
        batch.start(again)
    }

    var jobs: [Job] { page?.jobs ?? [] }

    /// The selected job: the full one once shown, the list's copy until then.
    var selected: Job? {
        guard let selection else { return nil }
        if let detail, detail.key == selection { return detail }
        return pageIndex.byKey[selection]
    }

    func reload() {
        Task { await refresh() }
    }

    /// The app came to the front: a mark may have been written meanwhile (the browser
    /// extension marks a job Applied through `vani jobs mark`), a run may have added
    /// postings, or a store the ranking reads may have changed, so re-list and re-read
    /// the open job rather than show the state from before.
    func reloadAfterActivation() {
        reload()
        if showSearches { reloadSearches() }
        if selection != nil { loadDetail() }
    }

    /// Why the label table is the built-in fallback (vani's could not be read), or
    /// nil once vani's own is loaded. Shown beside the filters: fallback words are
    /// never presented as vani's.
    private(set) var labelsNote: String? = "Vani's label table has not been read yet; showing built-in labels."
    private var labelsLoaded = false

    /// Read `vani labels --json` once; on failure keep the fallback, say so in
    /// `labelsNote` and try again at the next refresh.
    func loadLabels() async {
        guard !labelsLoaded else { return }
        let c = client()
        let result = await BlockingWork.run { try c.labels() }
        switch result {
        case let .success(table):
            Labels.install(table)
            labelsLoaded = true
            labelsNote = nil
        case let .failure(err):
            Labels.useFallback()
            labelsNote = "Showing built-in labels: vani labels could not be read (\(UserFacingErrorMapper.map(err).message))"
        }
    }

    /// Re-list (with stats and gaps while Insights shows them). A `quiet` list shows no progress: it
    /// is the reconcile after writes, over a page the owner is already working in.
    func refresh(quiet: Bool = false) async {
        await loadLabels()
        listGeneration += 1
        let gen = listGeneration
        let readStart = noteSaveClock
        // A list starting now reads every write made so far: a reconcile still waiting is not needed.
        reconcileGeneration += 1
        // The list this one supersedes is stopped rather than left to run to its timeout; its
        // result (cancelled) is dropped by the generation check below.
        listFlag?.set()
        let flag = CancelFlag()
        listFlag = flag
        if !quiet { loading = true }
        // Stats and gaps chart fit, relevance and priority, which postings awaiting
        // triage have none of: vani refuses them, so they are not asked.
        let c = client(), v = view, q = query, s = sort, f = filter, wantStats = showInsights && view.isRanked
        async let listed = BlockingWork.run { try c.list(v, query: q, sort: s, filter: f, cancellation: flag) }
        async let counted: Result<JobsStats, Error>? = wantStats
            ? BlockingWork.run { try c.stats(v, query: q, filter: f, cancellation: flag) }
            : nil
        async let gapped: Result<JobsGaps, Error>? = wantStats
            ? BlockingWork.run { try c.gaps(v, query: q, filter: f, cancellation: flag) }
            : nil
        let (result, statsResult, gapsResult) = await (listed, counted, gapped)
        var impressionKeys: [String]?
        guard gen == listGeneration else { return } // a newer list superseded this one
        loading = false
        listFlag = nil
        // The newest list read every write: a write made while it ran stopped it (`applyWrite`) or
        // started a newer one, so a list that lands here began after the last write.
        reconciling = false
        switch result {
        case let .success(p):
            learnReadStart = readStart
            page = p
            learnReadStart = nil
            pageLoadedAt = Date()
            error = nil
            // Only ranked roles were put in front of the owner to pass over; an
            // unranked posting awaiting triage is not "seen and passed".
            if v.isRanked { impressionKeys = p.jobs.prefix(JobsClient.impressionRows).map(\.key) }
        case let .failure(err):
            error = UserFacingErrorMapper.map(err).message
        }
        switch statsResult {
        case let .success(st)?:
            stats = st
            statsError = nil
        case let .failure(err)?:
            // Charts over an older selection never sit under the error that says this one failed.
            stats = nil
            statsError = UserFacingErrorMapper.map(err).message
        case nil:
            break
        }
        switch gapsResult {
        case let .success(g)?:
            gaps = g
            gapsError = nil
        case let .failure(err)?:
            gaps = nil
            gapsError = UserFacingErrorMapper.map(err).message
        case nil:
            break
        }
        // Last, so no await sits between the generation check above and the state it guards: a newer
        // list that landed during the report could otherwise be overwritten by this older one.
        if let impressionKeys { await reportImpressions(impressionKeys, view: v, generation: gen) }
    }

    /// Why the rows on screen could not be reported to `vani impressions log`;
    /// nil when they were. Reporting is measurement only: a failure never blocks
    /// the list, and it is kept here rather than dropped.
    private(set) var impressionsError: String?
    private(set) var impressionsUserError: UserFacingError?
    private var lastImpressions: (keys: [String], view: JobView, generation: Int)?
    private var retryingImpressions = false

    /// Retries logging impressions for the current list if it has not been superseded.
    func retryImpressions() async {
        guard !retryingImpressions else { return }
        guard let last = lastImpressions, last.generation == listGeneration else {
            dismissImpressionsError()
            return
        }
        retryingImpressions = true
        defer { retryingImpressions = false }
        await reportImpressions(last.keys, view: last.view, generation: last.generation)
    }

    /// Clears the impressions error banner.
    func dismissImpressionsError() {
        impressionsError = nil
        impressionsUserError = nil
    }

    /// Tells vani which rows the list put on screen (keys and positions only), so
    /// an unmarked job counts as seen-and-passed. One slate per view per day:
    /// refreshing again the same day logs only what is new.
    private func reportImpressions(_ keys: [String], view: JobView, generation gen: Int) async {
        lastImpressions = (keys, view, gen)
        let c = client(), slate = JobsClient.jobsSlate(view: view, day: Date())
        let result = await BlockingWork.run {
            try c.logImpressions(surface: .jobs, slate: slate, section: view.rawValue, keys: keys)
        }
        guard gen == listGeneration else { return }
        switch result {
        case .success:
            impressionsError = nil
            impressionsUserError = nil
        case let .failure(err):
            let mapped = UserFacingErrorMapper.map(err)
            impressionsError = mapped.message
            impressionsUserError = mapped
        }
    }

    func reloadSearches() {
        Task { await refreshSearches() }
    }

    /// Read `vani watchlist list --json`. A failure keeps the message and clears the list, so
    /// stale boards are not shown beside the reason they could not be refreshed.
    func refreshSearches() async {
        searchesGeneration += 1
        let gen = searchesGeneration
        searchesLoading = true
        let c = client()
        let result = await BlockingWork.run { try c.watchlist() }
        guard gen == searchesGeneration else { return }
        searchesLoading = false
        switch result {
        case let .success(list):
            searches = list
            searchesError = nil
        case let .failure(err):
            searches = []
            searchesError = UserFacingErrorMapper.map(err).message
        }
    }

    /// Turn every filter off.
    func clearFilter() { filter.clear() }

    private func loadDetail() {
        detailGeneration += 1
        let gen = detailGeneration
        detailError = nil
        guard let key = selection else { detail = nil; return }
        if detail?.key != key { detail = nil }
        let c = client()
        let readStart = noteSaveClock
        Task {
            let result = await BlockingWork.run { try c.show(key) }
            guard gen == detailGeneration else { return }
            switch result {
            case let .success(j):
                learnReadStart = readStart
                detail = j
                learnReadStart = nil
            case let .failure(err): detailError = UserFacingErrorMapper.map(err).message
            }
        }
    }

    private func reportActionError(
        _ error: Error,
        prefix: String = "",
        onRetry: (@MainActor () async -> Void)? = nil
    ) {
        let base = UserFacingErrorMapper.map(error)
        let mapped = prefix.isEmpty
            ? base
            : UserFacingError(
                message: "\(prefix)\(base.message)",
                technicalDetail: base.technicalDetail,
                canRetry: base.canRetry,
                recoveryHint: base.recoveryHint
            )
        presentActionError(mapped, onRetry: onRetry)
    }

    private func presentActionError(
        _ mapped: UserFacingError,
        via coordinator: FeedbackCoordinator? = nil,
        onRetry: (@MainActor () async -> Void)? = nil
    ) {
        let retryClosure = mapped.canRetry ? onRetry : nil
        actionError = mapped.message
        actionUserError = mapped
        actionRetry = retryClosure
        (coordinator ?? feedback)?.presentError(
            mapped,
            title: "Jobs",
            onRetry: retryClosure,
            onDismiss: { [weak self] in
                if self?.actionError == mapped.message {
                    self?.actionError = nil
                    self?.actionUserError = nil
                    self?.actionRetry = nil
                }
            }
        )
    }

    /// Set (or, with nil, clear) a job's mark. When the job leaves the current
    /// view, selection moves to the job that took its place, so a list can be
    /// worked through from the keyboard.
    func setMark(_ key: String, _ mark: JobMark?) async {
        let gen = listGeneration
        let previousMark = pageIndex.byKey[key]?.mark ?? (detail?.key == key ? detail?.mark : nil)
        let index = jobs.firstIndex { $0.key == key }
        let c = client()
        let result = await BlockingWork.run { try c.mark(key, mark) }
        switch result {
        case let .success(j):
            if detail?.key == key { detail = merged(j) }
            await applyWrite(j)
        case let .failure(err):
            reportActionError(err, onRetry: { [weak self] in
                guard let self, self.listGeneration == gen else { return }
                let currentMark = self.pageIndex.byKey[key]?.mark ?? (self.detail?.key == key ? self.detail?.mark : nil)
                guard currentMark == previousMark else { return }
                await self.setMark(key, mark)
            })
            return
        }
        if selection == key, pageIndex.byKey[key] == nil {
            selection = index.flatMap { jobs.isEmpty ? nil : jobs[min($0, jobs.count - 1)].key }
        }
    }

    /// What the "Would you apply?" control shows for a posting this session: its recorded verdict,
    /// or that it was answered earlier (vani refused a second answer; a notice, not an error).
    enum WouldApplyState: Equatable {
        case answered(AuditVerdict)
        case alreadyAnswered
    }

    private(set) var wouldApply: [String: WouldApplyState] = [:]
    /// Keys whose answer is being written, so a double tap sends one.
    private(set) var wouldApplyInFlight: Set<String> = []

    /// A maybe or a no waiting for its reason, by posting key: nothing is written until the owner
    /// picks one, says none, or cancels, as in the Audit tab.
    private(set) var wouldApplyPending: [String: AuditVerdict] = [:]

    /// A yes is written at once; a maybe or a no first asks what kept it from a yes.
    func chooseWouldApply(_ key: String, _ verdict: AuditVerdict) async {
        guard wouldApply[key] == nil, !wouldApplyInFlight.contains(key) else { return }
        if AuditReason.allowed(for: verdict) {
            wouldApplyPending[key] = verdict
        } else {
            await answerWouldApply(key, verdict)
        }
    }

    /// Writes the pending maybe or no with its reason, or with none.
    func giveWouldApplyReason(_ key: String, _ reason: AuditReason?) async {
        guard let verdict = wouldApplyPending[key] else { return }
        await answerWouldApply(key, verdict, reason: reason)
        if wouldApply[key] != nil { wouldApplyPending[key] = nil }
    }

    /// Takes the pending verdict back; nothing was written.
    func cancelWouldApplyReason(_ key: String) {
        wouldApplyPending[key] = nil
    }

    /// Record a one-tap verdict through `vani audit answer --shown`. A failure other than
    /// "already answered" goes to the same alert as a failed mark, and a pending reason stays.
    func answerWouldApply(_ key: String, _ verdict: AuditVerdict, reason: AuditReason? = nil) async {
        guard wouldApply[key] == nil, wouldApplyInFlight.insert(key).inserted else { return }
        defer { wouldApplyInFlight.remove(key) }
        let c = AuditClient(jobs: client())
        let result = await BlockingWork.run { try c.answerShown(key: key, verdict, reason: reason) }
        switch result {
        case .success:
            wouldApply[key] = .answered(verdict)
        case let .failure(err):
            if AuditClient.isAlreadyAnswered(err) {
                wouldApply[key] = .alreadyAnswered
            } else {
                reportActionError(err, onRetry: { [weak self] in
                    await self?.answerWouldApply(key, verdict, reason: reason)
                })
            }
        }
    }

    /// Set the stage of an applied job, or with nil set it back to plain applied. The job stays Applied, so
    /// it stays in its view and selection does not move.
    func setStage(_ key: String, _ stage: JobStage?) async {
        let gen = listGeneration
        let previousStage = pageIndex.byKey[key]?.stage ?? (detail?.key == key ? detail?.stage : nil)
        let c = client()
        let result = await BlockingWork.run { try c.stage(key, stage) }
        switch result {
        case let .success(j):
            if detail?.key == key { detail = merged(j) }
            await applyWrite(j)
        case let .failure(err):
            reportActionError(err, onRetry: { [weak self] in
                guard let self, self.listGeneration == gen else { return }
                let currentStage = self.pageIndex.byKey[key]?.stage ?? (self.detail?.key == key ? self.detail?.stage : nil)
                guard currentStage == previousStage else { return }
                await self.setStage(key, stage)
            })
        }
    }

    /// Put a successful mark, stage or note write into the list. The page is patched from vani's reply
    /// at once when `JobsPage.patched` can place it, and re-listed quietly once the writes stop
    /// (`reconcileDelay`): the patch leaves the row's ranking, the company factor on its company's
    /// other rows, rows past the limit and exclusions as they were listed, and the re-list makes the
    /// page vani's own again. It re-lists at once and visibly instead when the patch cannot place the
    /// write, when a visible list is in flight (it may have read the marks before the write and would
    /// land over the patch), and while Insights is open (its charts are over the selection, and only
    /// vani can recount them).
    private func applyWrite(_ reply: Job, ownNote: Bool = false) async {
        let next = page?.patched(with: reply, minRelevance: filter.minRelevance)
        if let next {
            patching = (reply.key, !ownNote)
            page = next
            patching = nil
        }
        if next == nil || loading || (showInsights && view.isRanked) {
            await refresh()
            return
        }
        // A quiet list started before this write may have read the marks before it: stop it, so its
        // page does not land over the patch, and reconcile after this write instead.
        if listFlag != nil {
            listGeneration += 1
            listFlag?.set()
            listFlag = nil
        }
        scheduleReconcile()
    }

    /// Re-list quietly `reconcileDelay` after the last write, unless another write or any list
    /// starts first (a list started after a write reads it).
    private func scheduleReconcile() {
        reconcileGeneration += 1
        let gen = reconcileGeneration
        reconciling = true
        let delay = reconcileDelay
        Task {
            try? await Task.sleep(nanoseconds: UInt64(max(0, delay) * 1_000_000_000))
            guard gen == reconcileGeneration else { return }
            await refresh(quiet: true)
        }
    }

    /// Adds the job's company to the exclusions Settings edits, and saves them;
    /// the re-list then hides its unmarked roles, and the next run drops them.
    /// Selection moves on as it does when a mark takes a job out of the view.
    /// This one write always re-lists: which postings the exclusion hides is vani's
    /// matching (company names normalised, and the config's other exclusion lists),
    /// over postings this page does not hold.
    func excludeCompany(of job: Job, using exclusions: ExclusionsEditor, feedback: FeedbackCoordinator? = nil) async {
        let index = jobs.firstIndex { $0.key == job.key }
        if let problem = await exclusions.add(job.company, to: \.companies) {
            presentActionError(
                UserFacingError(message: problem, canRetry: true),
                via: feedback,
                onRetry: { [weak self] in
                    await self?.excludeCompany(of: job, using: exclusions, feedback: feedback)
                }
            )
            return
        }
        await refresh()
        if selection == job.key, pageIndex.byKey[job.key] == nil {
            selection = index.flatMap { jobs.isEmpty ? nil : jobs[min($0, jobs.count - 1)].key }
        }
        let company = job.company
        (feedback ?? self.feedback)?.showUndo(message: "Excluded \u{201C}\(company)\u{201D}.") { [weak self] in
            guard let self else { return }
            await self.unexcludeCompany(company, using: exclusions)
        }
    }

    func unexcludeCompany(_ company: String, using exclusions: ExclusionsEditor) async {
        if let problem = await exclusions.remove(company, from: \.companies) {
            presentActionError(
                UserFacingError(message: problem, canRetry: true),
                onRetry: { [weak self] in
                    await self?.unexcludeCompany(company, using: exclusions)
                }
            )
            return
        }
        await refresh()
    }

    /// Takes the single-flight flag for an export, including the alert and the save panel
    /// that follow the check. False when one is already in flight.
    func beginExport() -> Bool {
        guard !exporting else { return false }
        exporting = true
        return true
    }

    /// Releases the flag `beginExport` took. The menu stays disabled until this runs,
    /// which is after the panels return or the user cancels.
    func endExport() {
        exporting = false
    }

    /// What exporting `scope` of the list as it is viewed would write, written nowhere: how many of
    /// those roles an earlier export wrote. Nil when the check failed (`actionError` says why).
    ///
    /// A flight that already holds `exporting` keeps it. This method clears the flag only when it
    /// took the flag itself, so the alert and the save panel that follow a check are not left open
    /// to a second export.
    func checkExport(
        _ scope: JobsExportScope,
        onRetry: (@MainActor () async -> Void)? = nil
    ) async -> JobsExport? {
        let owns = !exporting
        if owns { exporting = true }
        defer { if owns { exporting = false } }
        let c = client(), v = view, q = query, s = sort, f = filter
        switch await BlockingWork.run({ try c.exportCheck(v, query: q, sort: s, filter: f, scope) }) {
        case let .success(reply): return reply
        case let .failure(err):
            reportActionError(err, prefix: "Export failed: ", onRetry: onRetry)
            return nil
        }
    }

    /// Write the list as it is viewed, sorted and filtered (its first N roles, or the roles `scope`
    /// names) to `url` as an Excel workbook. `already` is the owner's answer about roles exported
    /// before; nil when the check found none, so vani refuses if one was exported meanwhile.
    ///
    /// Same flag rule as `checkExport`: a caller that already began the flight keeps it until
    /// `endExport`.
    func export(_ scope: JobsExportScope, to url: URL, already: JobsAlreadyExported?) async {
        let owns = !exporting
        if owns { exporting = true }
        defer { if owns { exporting = false } }
        let c = client(), v = view, q = query, s = sort, f = filter
        let result = await BlockingWork.run { try c.export(v, query: q, sort: s, filter: f, scope, to: url, already: already) }
        switch result {
        case let .success(reply): exported = (URL(fileURLWithPath: reply.path), reply.summary(scope))
        case let .failure(err):
            reportActionError(err, prefix: "Export failed: ", onRetry: { [weak self] in
                await self?.export(scope, to: url, already: already)
            })
        }
    }

    /// Toggle: marking a job with the mark it already has clears it.
    func toggle(_ job: Job, _ mark: JobMark) async {
        await setMark(job.key, job.mark == mark ? nil : mark)
    }

    /// The note vani has for `key` as far as this page knows; nil when the job is on neither the
    /// page nor the detail.
    private func learnNote(_ job: Job) {
        guard inflightNotes[job.key] == nil, ownReplyKey != job.key, !notesFinalizing.contains(job.key) else { return }
        if let patching, !(patching.learns && patching.key == job.key) { return }
        if let start = learnReadStart, start < notePruneFloor || (noteSaveGeneration[job.key] ?? 0) > start { return }
        let note = (job.note ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        // A read with no note for a job whose non-blank note this app just confirmed by a save is no
        // evidence the note is gone: the resident reader's list can lag a write. A read that carries a
        // note ends that protection and is believed.
        if note.isEmpty, notesConfirmedBySave.contains(job.key) {
            notesUnsettled.insert(job.key)
            return
        }
        notesConfirmedBySave.remove(job.key)
        notesUnsettled.remove(job.key)
        confirmedNotes[job.key] = note
    }

    /// Forgets the save bookkeeping of a job that is on neither the page nor the detail and has no draft
    /// or save in flight, so it does not grow with every job ever noted.
    private func pruneNoteBookkeeping() {
        let held = Set(noteSaveGeneration.keys).union(notesConfirmedBySave).union(notesUnsettled)
        guard !held.isEmpty else { return }
        var live = Set(pageIndex.byKey.keys)
        if let detail { live.insert(detail.key) }
        live.formUnion(noteDrafts.keys)
        live.formUnion(notesSaving)
        live.formUnion(inflightNotes.keys)
        let gone = held.subtracting(live)
        guard !gone.isEmpty else { return }
        for key in gone {
            noteSaveGeneration[key] = nil
            notesConfirmedBySave.remove(key)
            notesUnsettled.remove(key)
        }
        notePruneFloor = noteSaveClock
    }

    /// The newest note state this app knows for `key`: the save in flight, else the confirmed note;
    /// nil when the note was never read.
    private func knownNote(_ key: String) -> String? { inflightNotes[key] ?? confirmedNotes[key] }

    /// Whether a draft is no change from the newest known note. A blank draft is no change either
    /// when the stored note was never read: saving it would clear a note nobody saw.
    private func isNoChange(_ key: String, _ trimmed: String) -> Bool {
        if notesUnsettled.contains(key) { return false }
        let known = knownNote(key)
        return trimmed == known || (trimmed.isEmpty && known == nil)
    }

    /// Keep what is typed in the note box for `key` as its draft (nothing when it equals the saved note).
    /// A blank box for a job whose stored note this app never read keeps no draft: saving it would
    /// clear a note nobody saw. Only an edit of a known note can clear it.
    func editNote(_ key: String, _ text: String) {
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        // While a save of this job runs, no draft is dropped as "no change": a draft equal to the text in
        // flight is the only copy of it if that save fails (saveNote restores or keeps it, and clears it
        // once the save confirms).
        if inflightNotes[key] == nil, isNoChange(key, trimmed) {
            noteDrafts[key] = nil
        } else {
            noteDrafts[key] = text
            // Typed back to the confirmed note while a save of this job runs: an undo of that save, which
            // nothing else would send (the pane commits on blur, and this draft is no longer "unsaved"
            // to anyone who compares with the list). Saved, latest wins, when that save ends. Any other
            // text stays an open draft until it is committed, as flushNoteDrafts reports.
            if notesSaving.contains(key), trimmed == confirmedNotes[key] { notesQueued.insert(key) }
        }
    }

    /// Save the draft for `key`, if it differs from the saved note and fits. One save per job at a time:
    /// a draft committed while a save of the same job is in flight is queued and saved, as it stands
    /// then, when that save ends (false is returned for the queued call). An oversized draft is kept,
    /// unsaved, for the pane to show.
    @discardableResult
    func commitNote(_ key: String) async -> Bool {
        guard let text = noteDrafts[key] else { return false }
        if notesSaving.contains(key) { notesQueued.insert(key); return false }
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if isNoChange(key, trimmed) { noteDrafts[key] = nil; return false }
        guard trimmed.utf8.count <= JobsClient.maxNoteBytes else { return false }
        notesSaving.insert(key)
        let saved = await saveNote(key, text)
        notesSaving.remove(key)
        if notesQueued.remove(key) != nil, noteDrafts[key] != nil {
            return await commitNote(key) || saved
        }
        return saved
    }

    /// How long a quit waits for open note drafts to be saved.
    static let quitFlushTimeout: TimeInterval = 5

    private var flushOutstanding = 0

    /// Save every open note draft, waiting at most `timeout` seconds (a save already in flight counts).
    /// Returns the keys whose drafts are still unsaved: a save that failed, an oversized draft, or one
    /// still running at the deadline. The caller must not discard those silently (the app asks at quit).
    func flushNoteDrafts(timeout: TimeInterval = JobsModel.quitFlushTimeout) async -> [String] {
        let deadline = Date().addingTimeInterval(timeout)
        let keys = noteDrafts.keys.sorted()
        flushOutstanding += keys.count
        for key in keys {
            Task {
                _ = await commitNote(key)
                flushOutstanding -= 1
            }
        }
        while (flushOutstanding > 0 || !notesSaving.isEmpty) && Date() < deadline {
            try? await Task.sleep(nanoseconds: 20_000_000)
        }
        return noteDrafts.keys.sorted()
    }

    @discardableResult
    func saveNote(_ key: String, _ text: String) async -> Bool {
        let c = client()
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        inflightNotes[key] = trimmed
        noteSaveClock += 1
        noteSaveGeneration[key] = noteSaveClock
        notesUnsettled.remove(key)
        let result = await BlockingWork.run { try c.note(key, trimmed) }
        inflightNotes[key] = nil
        noteSaveClock += 1
        noteSaveGeneration[key] = noteSaveClock
        switch result {
        case let .success(j):
            confirmedNotes[key] = trimmed
            notesUnsettled.remove(key)
            notesFinalizing.insert(key)
            defer { notesFinalizing.remove(key) }
            if trimmed.isEmpty { notesConfirmedBySave.remove(key) } else { notesConfirmedBySave.insert(key) }
            if let draft = noteDrafts[key], draft.trimmingCharacters(in: .whitespacesAndNewlines) == trimmed {
                noteDrafts[key] = nil
            }
            if detail?.key == key {
                ownReplyKey = key
                detail = merged(j)
                ownReplyKey = nil
            }
            await applyWrite(j, ownNote: true)
            return true
        case let .failure(err):
            // The text that failed to save is not lost: it is the draft again unless a newer one was typed.
            if noteDrafts[key] == nil { noteDrafts[key] = trimmed }
            reportActionError(err, onRetry: { [weak self] in
                guard let self else { return }
                if self.noteDrafts[key] == nil { self.noteDrafts[key] = trimmed }
                _ = await self.commitNote(key)
            })
            return false
        }
    }

    /// A mark or note reply carries no description and no `resume` summary (only `jobs show` does); keep
    /// the ones already shown, so saving a job never turns its resumes into "no resume".
    private func merged(_ j: Job) -> Job {
        var out = j
        if out.description == nil { out.description = detail?.description }
        if out.resume == nil, detail?.key == out.key { out.resume = detail?.resume }
        return out
    }
}
