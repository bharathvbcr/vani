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
/// Page snapshot and load-lifecycle state for the Jobs tab. Views that depend only on the loaded
/// list (list rows, toolbar menus, base scatter plot) observe this store and are not invalidated
/// by selection, query, or note-draft edits.
@MainActor
@Observable
final class JobsPageState {
    var snapshot: IndexedJobsPage?
    /// When `page` was last read from vani without error. While `error` is set the rows on screen are
    /// from this time, not current (`lastGoodLoad`).
    var pageLoadedAt: Date?
    /// Distributions over the selection, loaded with the list while Insights is open.
    var stats: JobsStats?
    var statsError: String?
    /// "Skills to build" (`vani jobs gaps`) over the same selection, loaded with the stats.
    /// Display-only: nothing here reaches the list. Cleared when a reload fails, so a
    /// failure never sits under another selection's skills.
    var gaps: JobsGaps?
    var gapsError: String?
    var loading = false
    var error: String?
    /// A quiet re-list (one that shows no progress) is waiting or running.
    var reconciling = false
    /// Why the rows on screen could not be reported to `vani impressions log`;
    /// nil when they were. Reporting is measurement only: a failure never blocks
    /// the list, and it is kept here rather than dropped.
    var impressionsError: String?
    /// Why the label table is the built-in fallback (vani's could not be read), or
    /// nil once vani's own is loaded. Shown beside the filters: fallback words are
    /// never presented as vani's.
    var labelsNote: String? = "Vani's label table has not been read yet; showing built-in labels."
    /// An export is being written.
    var exporting = false
    /// The workbook the last export wrote and what it holds, shown as an alert.
    var exported: (url: URL, summary: String)?

    var page: JobsPage? { snapshot?.page }
    var jobs: [Job] { snapshot?.jobs ?? [] }
    /// The time the rows on screen were last read, once a refresh has failed since; nil while they
    /// are current (or there are none). A failed refresh keeps the rows, so they are never shown as
    /// current without this.
    var lastGoodLoad: Date? { snapshot != nil && error != nil ? pageLoadedAt : nil }
    var scatterPoints: [Job] { snapshot?.scatterPoints ?? [] }

    func visibleJobs(hidingDuplicates: Bool) -> [Job] {
        snapshot?.visibleJobs(hidingDuplicates: hidingDuplicates) ?? []
    }

    func visibleKeys(hidingDuplicates: Bool) -> [String] {
        snapshot?.visibleKeys(hidingDuplicates: hidingDuplicates) ?? []
    }

    func job(for key: String) -> Job? {
        snapshot?.byKey[key]
    }

    func others(of key: String) -> [Job] {
        snapshot?.postingGroups.others(of: key) ?? []
    }
}

/// High-churn selection state (`selection`, `selectedKeys`), isolated so arrow-key triage and
/// multi-selection never invalidate views that only depend on the page snapshot.
@MainActor
@Observable
final class JobsSelectionState {
    @ObservationIgnored var onSelectionChange: ((_ old: String?, _ new: String?) -> Void)?

    /// The one open role, shown in the detail pane; nil when none is, or several are selected. Setting
    /// it selects that role alone.
    var selection: String? {
        didSet {
            if oldValue != selection {
                onSelectionChange?(oldValue, selection)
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
}

/// Search, filter, view, and sort state for the Jobs tab.
@MainActor
@Observable
final class JobsSearchState {
    @ObservationIgnored var onViewChange: ((_ old: JobView, _ new: JobView) -> Void)?
    @ObservationIgnored var onSortChange: (() -> Void)?
    @ObservationIgnored var onFilterChange: (() -> Void)?

    var view: JobView = .new {
        didSet {
            guard oldValue != view else { return }
            onViewChange?(oldValue, view)
        }
    }
    var query = ""
    var sort: JobSort = JobSort.defaultSort(for: .new) {
        didSet { if oldValue != sort { onSortChange?() } }
    }
    var filter = JobFilter() {
        didSet { if oldValue != filter { onFilterChange?() } }
    }

    /// Turn every filter off.
    func clearFilter() { filter.clear() }
}

/// Detail-pane interaction state (`detail`, `noteDrafts`, `wouldApply`), isolated so typing notes
/// or answering "Would you apply?" never invalidates the list, toolbar menus, or Insights charts.
@MainActor
@Observable
final class JobsDetailState {
    @ObservationIgnored var onDetailChange: ((Job?) -> Void)?

    /// The selected job as `vani jobs show` returned it (with its description).
    var detail: Job? {
        didSet { onDetailChange?(detail) }
    }
    var detailError: String?
    /// Notes typed in the detail pane and not yet saved, by job key. A draft is dropped once it is
    /// saved or typed back to the saved note; one that could not be saved stays, and the pane
    /// shows it again when the job is reopened.
    var noteDrafts: [String: String] = [:]
    /// Whether any note draft is open (unsaved).
    var hasNoteDrafts: Bool { !noteDrafts.isEmpty }
    var wouldApply: [String: JobsModel.WouldApplyState] = [:]
    /// Keys whose answer is being written, so a double tap sends one.
    var wouldApplyInFlight: Set<String> = []
    /// A maybe or a no waiting for its reason, by posting key: nothing is written until the owner
    /// picks one, says none, or cancels, as in the Audit tab.
    var wouldApplyPending: [String: AuditVerdict] = [:]
}

@MainActor
@Observable
final class JobsModel {
    /// Focused child stores: views subscribe directly to the store(s) they need so unrelated
    /// mutations do not trigger cross-pane invalidations.
    let pageState = JobsPageState()
    let selectionState = JobsSelectionState()
    let searchState = JobsSearchState()
    let detailState = JobsDetailState()

    var view: JobView {
        get { searchState.view }
        set { searchState.view = newValue }
    }
    var query: String {
        get { searchState.query }
        set { searchState.query = newValue }
    }
    var sort: JobSort {
        get { searchState.sort }
        set { searchState.sort = newValue }
    }
    var filter: JobFilter {
        get { searchState.filter }
        set { searchState.filter = newValue }
    }
    /// The Insights pane (charts over the current selection) is open.
    var showInsights = false {
        didSet { if showInsights, !oldValue { reload() } }
    }
    /// The one open role, shown in the detail pane; nil when none is, or several are selected. Setting
    /// it selects that role alone.
    var selection: String? {
        get { selectionState.selection }
        set { selectionState.selection = newValue }
    }
    /// Every selected row (⌘-click, ⇧-click). One key makes it the open role (`selection`); several
    /// show the selection pane, whose action is the batch re-triage. Mark shortcuts stay one-role.
    var selectedKeys: Set<String> {
        get { selectionState.selectedKeys }
        set { selectionState.selectedKeys = newValue }
    }

    /// Several rows are selected.
    var isMultiSelection: Bool { selectionState.isMultiSelection }

    /// The selected roles in list order (selected rows a reload removed are left out).
    var selectedJobs: [Job] {
        let keys = selectionState.selectedKeys
        guard !keys.isEmpty else { return [] }
        if keys.count == 1, let only = keys.first {
            return pageState.job(for: only).map { [$0] } ?? []
        }
        return pageState.jobs.filter { keys.contains($0.key) }
    }

    var snapshot: IndexedJobsPage? { pageState.snapshot }
    var page: JobsPage? { pageState.page }
    var pageLoadedAt: Date? { pageState.pageLoadedAt }
    var lastGoodLoad: Date? { pageState.lastGoodLoad }
    var stats: JobsStats? { pageState.stats }
    var statsError: String? { pageState.statsError }
    var gaps: JobsGaps? { pageState.gaps }
    var gapsError: String? { pageState.gapsError }
    var loading: Bool { pageState.loading }
    var error: String? { pageState.error }
    var detail: Job? { detailState.detail }
    var detailError: String? { detailState.detailError }
    /// The last failed mark or note, shown as an alert.
    var actionError: String?
    /// An export is being written.
    var exporting: Bool { pageState.exporting }
    /// The workbook the last export wrote and what it holds, shown as an alert.
    var exported: (url: URL, summary: String)? {
        get { pageState.exported }
        set { pageState.exported = newValue }
    }

    /// The "Saved searches" section is open. It reads the watchlist when opened.
    var showSearches = false {
        didSet { if showSearches, !oldValue { reloadSearches() } }
    }
    private(set) var searches: [WatchlistEntry] = []
    /// Why the watchlist could not be read; shown in place of the list, never as an empty list.
    private(set) var searchesError: String?
    private(set) var searchesLoading = false

    private let client: () -> JobsClient
    @ObservationIgnored private var searchesGeneration = 0
    @ObservationIgnored private var listGeneration = 0
    /// Stops the newest list's `vani` children; set (and replaced) when a newer list supersedes it.
    /// Non-nil while that list runs.
    @ObservationIgnored private var listFlag: CancelFlag?
    /// Counts writes; a reconcile waits for the writes to stop, and runs only if none came after it.
    @ObservationIgnored private var reconcileGeneration = 0
    /// How long after the last write the quiet re-list starts, so a burst of writes costs one list.
    @ObservationIgnored var reconcileDelay: TimeInterval = 0.5
    /// A quiet re-list (one that shows no progress) is waiting or running.
    var reconciling: Bool { pageState.reconciling }
    @ObservationIgnored private var detailGeneration = 0
    /// Notes typed in the detail pane and not yet saved, by job key.
    var noteDrafts: [String: String] { detailState.noteDrafts }
    /// Whether any note draft is open (unsaved).
    var hasNoteDrafts: Bool { detailState.hasNoteDrafts }
    @ObservationIgnored private var notesSaving: Set<String> = []
    /// Jobs whose draft was committed while a save of the same job was in flight; the save that is
    /// running saves the newest draft once it ends (latest wins).
    @ObservationIgnored private var notesQueued: Set<String> = []
    /// The note vani holds for a job, as far as this app knows: read from the list or the detail, or
    /// confirmed by a save. Kept apart from the list, which loses a job that leaves the filter and
    /// lags behind a save in flight. A job with no entry has never been read (a blank draft for it
    /// is not a clear).
    @ObservationIgnored private var confirmedNotes: [String: String] = [:]
    /// The text of the note save running for a job. A read that lands meanwhile may predate it, so
    /// it is ignored; the save's own reply settles the record.
    @ObservationIgnored private var inflightNotes: [String: String] = [:]
    /// Moves whenever a note save for a job starts or ends. A read of that job (the detail) records it
    /// when it starts and, if it moved by the time the read lands, the read may predate the save, so
    /// what it holds of the note is not learned (the same rule a list read follows through
    /// `applyWrite`, which stops a list that started before a write).
    @ObservationIgnored private var notesConfirmedBySave: Set<String> = []
    @ObservationIgnored private var noteSaveGeneration: [String: Int] = [:]
    /// Ticks at every save start and end; `noteSaveGeneration` holds the tick of a job's latest one, so a
    /// read that began at tick T predates a save of a job when that job's generation is above T.
    @ObservationIgnored private var noteSaveClock = 0
    /// Ticks below this were forgotten by `pruneNoteBookkeeping`: a read that began before it cannot tell
    /// whether it predates a save, so it learns no note.
    @ObservationIgnored private var notePruneFloor = 0
    /// Set while a read that began at this tick is being shown: it learns no note of a job saved since.
    @ObservationIgnored private var learnReadStart: Int?
    /// Set while a save's own reply is being placed in the detail and the page: the reply is no read of
    /// vani's state after the save, so it learns nothing (the save already settled the record).
    @ObservationIgnored private var ownReplyKey: String?
    /// Jobs whose save succeeded and is still placing its reply and re-listing: a read landing meanwhile
    /// began before the save finished, so it learns nothing of that job.
    @ObservationIgnored private var notesFinalizing: Set<String> = []
    /// Set while a write's reply is patched into the page: the other rows are what the page already held,
    /// not a read, so only the written job (and not for a note save's own reply) is learned.
    @ObservationIgnored private var patching: (key: String, learns: Bool)?
    /// Jobs whose note a read after the save reported blank while the save's confirmation still stood:
    /// the note is neither erased nor trusted, so no draft for it is dropped as "no change" (a commit
    /// sends it, and the write's reply settles it).
    @ObservationIgnored private var notesUnsettled: Set<String> = []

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
            return self.detailState.detail?.key == key ? self.detailState.detail : self.pageState.job(for: key)
        }
        self.retriage.otherBusy = { [weak self] in self?.batch.isBusy ?? false }
        self.batch.otherBusy = { [weak self] in self?.retriage.isBusy ?? false }
        self.batch.onManualChange = { [weak self] in
            guard let self else { return }
            await refresh()
            if selectionState.selection != nil { loadDetail() }
        }
        self.retriage.onManualChange = { [weak self] key in await self?.reloadAfterManualTriage(key) }
        self.retriage.candidate = { [weak self] key in
            guard let self else { return nil }
            return self.detailState.detail?.key == key ? self.detailState.detail : self.pageState.job(for: key)
        }
        self.selectionState.onSelectionChange = { [weak self] oldValue, _ in
            guard let self else { return }
            // The detail pane is rebuilt per job, so a note typed in it is saved here, where every
            // way the selection moves (arrow keys, a click, a mark or exclusion moving it, a view
            // change, a refresh) passes, not in the view that is about to be torn down.
            if let oldValue, self.detailState.noteDrafts[oldValue] != nil {
                Task { await self.commitNote(oldValue) }
            }
            self.loadDetail()
        }
        self.searchState.onViewChange = { [weak self] oldValue, newValue in
            guard let self else { return }
            self.selectionState.selection = nil
            self.selectionState.selectedKeys = []
            // A sort still at the old view's default follows the view; one the owner
            // picked stays. Setting `sort` relists, so only one list is asked for.
            let next = JobSort.defaultSort(for: newValue)
            // A picked order the new view cannot offer (priority in Awaiting triage)
            // also gives way to the view's own.
            if (self.searchState.sort == JobSort.defaultSort(for: oldValue)
                || !JobSort.options(for: newValue).contains(self.searchState.sort)),
               self.searchState.sort != next {
                self.searchState.sort = next
            } else {
                self.reload()
            }
        }
        self.searchState.onSortChange = { [weak self] in self?.reload() }
        self.searchState.onFilterChange = { [weak self] in self?.reload() }
        self.detailState.onDetailChange = { [weak self] detail in
            guard let self else { return }
            if let detail { self.learnNote(detail) }
            self.pruneNoteBookkeeping()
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
        let keys = Set(batch.changedKeys).intersection(jobs.map(\.key))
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

    var jobs: [Job] { pageState.jobs }

    /// The selected job: the full one once shown, the list's copy until then.
    var selected: Job? {
        guard let selection = selectionState.selection else { return nil }
        if let detail = detailState.detail, detail.key == selection { return detail }
        return pageState.job(for: selection)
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
    var labelsNote: String? { pageState.labelsNote }
    @ObservationIgnored private var labelsLoaded = false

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
            pageState.labelsNote = nil
        case let .failure(err):
            Labels.useFallback()
            pageState.labelsNote = "Showing built-in labels: vani labels could not be read (\(err))"
        }
    }

    private func assignSnapshot(_ indexed: IndexedJobsPage) {
        pageState.snapshot = indexed
        if let patching {
            if patching.learns, let job = indexed.byKey[patching.key] {
                learnNote(job)
            }
        } else {
            indexed.jobs.forEach(learnNote)
        }
        pruneNoteBookkeeping()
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
        if !quiet { pageState.loading = true }
        // Stats and gaps chart fit, relevance and priority, which postings awaiting
        // triage have none of: vani refuses them, so they are not asked.
        let c = client()
        let v = searchState.view, q = searchState.query, s = searchState.sort, f = searchState.filter
        let wantStats = showInsights && v.isRanked
        // Build the immutable IndexedJobsPage off @MainActor so Unicode folding and dictionary
        // construction never stall interactive UI frames.
        async let listed = BlockingWork.run {
            IndexedJobsPage(try c.list(v, query: q, sort: s, filter: f, cancellation: flag))
        }
        async let counted: Result<JobsStats, Error>? = wantStats
            ? BlockingWork.run { try c.stats(v, query: q, filter: f, cancellation: flag) }
            : nil
        async let gapped: Result<JobsGaps, Error>? = wantStats
            ? BlockingWork.run { try c.gaps(v, query: q, filter: f, cancellation: flag) }
            : nil
        let (result, statsResult, gapsResult) = await (listed, counted, gapped)
        var impressionKeys: [String]?
        guard gen == listGeneration else { return } // a newer list superseded this one
        pageState.loading = false
        listFlag = nil
        // The newest list read every write: a write made while it ran stopped it (`applyWrite`) or
        // started a newer one, so a list that lands here began after the last write.
        pageState.reconciling = false
        switch result {
        case let .success(indexed):
            learnReadStart = readStart
            assignSnapshot(indexed)
            learnReadStart = nil
            pageState.pageLoadedAt = Date()
            pageState.error = nil
            // Only ranked roles were put in front of the owner to pass over; an
            // unranked posting awaiting triage is not "seen and passed".
            if v.isRanked { impressionKeys = Array(indexed.keys.prefix(JobsClient.impressionRows)) }
        case let .failure(err):
            pageState.error = String(describing: err)
        }
        switch statsResult {
        case let .success(st)?:
            pageState.stats = st
            pageState.statsError = nil
        case let .failure(err)?:
            // Charts over an older selection never sit under the error that says this one failed.
            pageState.stats = nil
            pageState.statsError = String(describing: err)
        case nil:
            break
        }
        switch gapsResult {
        case let .success(g)?:
            pageState.gaps = g
            pageState.gapsError = nil
        case let .failure(err)?:
            pageState.gaps = nil
            pageState.gapsError = String(describing: err)
        case nil:
            break
        }
        // Last, so no await sits between the generation check above and the state it guards: a newer
        // list that landed during the report could otherwise be overwritten by this older one.
        if let impressionKeys { await reportImpressions(impressionKeys, view: v) }
    }

    /// Why the rows on screen could not be reported to `vani impressions log`;
    /// nil when they were. Reporting is measurement only: a failure never blocks
    /// the list, and it is kept here rather than dropped.
    var impressionsError: String? { pageState.impressionsError }

    /// Tells vani which rows the list put on screen (keys and positions only), so
    /// an unmarked job counts as seen-and-passed. One slate per view per day:
    /// refreshing again the same day logs only what is new.
    private func reportImpressions(_ keys: [String], view: JobView) async {
        let c = client(), slate = JobsClient.jobsSlate(view: view, day: Date())
        let result = await BlockingWork.run {
            try c.logImpressions(surface: .jobs, slate: slate, section: view.rawValue, keys: keys)
        }
        switch result {
        case .success: pageState.impressionsError = nil
        case let .failure(err): pageState.impressionsError = String(describing: err)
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
            searchesError = String(describing: err)
        }
    }

    /// Turn every filter off.
    func clearFilter() { searchState.clearFilter() }

    private func loadDetail() {
        detailGeneration += 1
        let gen = detailGeneration
        detailState.detailError = nil
        guard let key = selectionState.selection else { detailState.detail = nil; return }
        if detailState.detail?.key != key { detailState.detail = nil }
        let c = client()
        let readStart = noteSaveClock
        Task {
            let result = await BlockingWork.run { try c.show(key) }
            guard gen == detailGeneration else { return }
            switch result {
            case let .success(j):
                learnReadStart = readStart
                detailState.detail = j
                learnReadStart = nil
            case let .failure(err): detailState.detailError = String(describing: err)
            }
        }
    }

    /// Set (or, with nil, clear) a job's mark. When the job leaves the current
    /// view, selection moves to the job that took its place, so a list can be
    /// worked through from the keyboard.
    func setMark(_ key: String, _ mark: JobMark?) async {
        let index = jobs.firstIndex { $0.key == key }
        let c = client()
        let result = await BlockingWork.run { try c.mark(key, mark) }
        switch result {
        case let .success(j):
            if detailState.detail?.key == key { detailState.detail = merged(j) }
            await applyWrite(j)
        case let .failure(err):
            actionError = String(describing: err)
            return
        }
        if selectionState.selection == key, pageState.job(for: key) == nil {
            selectionState.selection = index.flatMap { jobs.isEmpty ? nil : jobs[min($0, jobs.count - 1)].key }
        }
    }

    /// What the "Would you apply?" control shows for a posting this session: its recorded verdict,
    /// or that it was answered earlier (vani refused a second answer; a notice, not an error).
    enum WouldApplyState: Equatable {
        case answered(AuditVerdict)
        case alreadyAnswered
    }

    var wouldApply: [String: WouldApplyState] { detailState.wouldApply }
    /// Keys whose answer is being written, so a double tap sends one.
    var wouldApplyInFlight: Set<String> { detailState.wouldApplyInFlight }
    /// A maybe or a no waiting for its reason, by posting key: nothing is written until the owner
    /// picks one, says none, or cancels, as in the Audit tab.
    var wouldApplyPending: [String: AuditVerdict] { detailState.wouldApplyPending }

    /// A yes is written at once; a maybe or a no first asks what kept it from a yes.
    func chooseWouldApply(_ key: String, _ verdict: AuditVerdict) async {
        guard detailState.wouldApply[key] == nil, !detailState.wouldApplyInFlight.contains(key) else { return }
        if AuditReason.allowed(for: verdict) {
            detailState.wouldApplyPending[key] = verdict
        } else {
            await answerWouldApply(key, verdict)
        }
    }

    /// Writes the pending maybe or no with its reason, or with none.
    func giveWouldApplyReason(_ key: String, _ reason: AuditReason?) async {
        guard let verdict = detailState.wouldApplyPending[key] else { return }
        await answerWouldApply(key, verdict, reason: reason)
        if detailState.wouldApply[key] != nil { detailState.wouldApplyPending[key] = nil }
    }

    /// Takes the pending verdict back; nothing was written.
    func cancelWouldApplyReason(_ key: String) {
        detailState.wouldApplyPending[key] = nil
    }

    /// Record a one-tap verdict through `vani audit answer --shown`. A failure other than
    /// "already answered" goes to the same alert as a failed mark, and a pending reason stays.
    func answerWouldApply(_ key: String, _ verdict: AuditVerdict, reason: AuditReason? = nil) async {
        guard detailState.wouldApply[key] == nil, detailState.wouldApplyInFlight.insert(key).inserted else { return }
        defer { detailState.wouldApplyInFlight.remove(key) }
        let c = AuditClient(jobs: client())
        let result = await BlockingWork.run { try c.answerShown(key: key, verdict, reason: reason) }
        switch result {
        case .success:
            detailState.wouldApply[key] = .answered(verdict)
        case let .failure(err):
            if AuditClient.isAlreadyAnswered(err) {
                detailState.wouldApply[key] = .alreadyAnswered
            } else {
                actionError = String(describing: err)
            }
        }
    }

    /// Set the stage of an applied job, or with nil set it back to plain applied. The job stays Applied, so
    /// it stays in its view and selection does not move.
    func setStage(_ key: String, _ stage: JobStage?) async {
        let c = client()
        let result = await BlockingWork.run { try c.stage(key, stage) }
        switch result {
        case let .success(j):
            if detailState.detail?.key == key { detailState.detail = merged(j) }
            await applyWrite(j)
        case let .failure(err):
            actionError = String(describing: err)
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
        let next = pageState.snapshot?.patched(with: reply, minRelevance: searchState.filter.minRelevance)
        if let next {
            patching = (reply.key, !ownNote)
            assignSnapshot(next)
            patching = nil
        }
        if next == nil || pageState.loading || (showInsights && searchState.view.isRanked) {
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
        pageState.reconciling = true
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
    func excludeCompany(of job: Job, using exclusions: ExclusionsEditor) async {
        let index = jobs.firstIndex { $0.key == job.key }
        if let problem = await exclusions.add(job.company, to: \.companies) {
            actionError = problem
            return
        }
        await refresh()
        if selectionState.selection == job.key, pageState.job(for: job.key) == nil {
            selectionState.selection = index.flatMap { jobs.isEmpty ? nil : jobs[min($0, jobs.count - 1)].key }
        }
    }

    /// Takes the single-flight flag for an export, including the alert and the save panel
    /// that follow the check. False when one is already in flight.
    func beginExport() -> Bool {
        guard !pageState.exporting else { return false }
        pageState.exporting = true
        return true
    }

    /// Releases the flag `beginExport` took. The menu stays disabled until this runs,
    /// which is after the panels return or the user cancels.
    func endExport() {
        pageState.exporting = false
    }

    /// What exporting `scope` of the list as it is viewed would write, written nowhere: how many of
    /// those roles an earlier export wrote. Nil when the check failed (`actionError` says why).
    ///
    /// A flight that already holds `exporting` keeps it. This method clears the flag only when it
    /// took the flag itself, so the alert and the save panel that follow a check are not left open
    /// to a second export.
    func checkExport(_ scope: JobsExportScope) async -> JobsExport? {
        let owns = !pageState.exporting
        if owns { pageState.exporting = true }
        defer { if owns { pageState.exporting = false } }
        let c = client(), v = searchState.view, q = searchState.query, s = searchState.sort, f = searchState.filter
        switch await BlockingWork.run({ try c.exportCheck(v, query: q, sort: s, filter: f, scope) }) {
        case let .success(reply): return reply
        case let .failure(err):
            actionError = "Export failed: \(err)"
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
        let owns = !pageState.exporting
        if owns { pageState.exporting = true }
        defer { if owns { pageState.exporting = false } }
        let c = client(), v = searchState.view, q = searchState.query, s = searchState.sort, f = searchState.filter
        let result = await BlockingWork.run { try c.export(v, query: q, sort: s, filter: f, scope, to: url, already: already) }
        switch result {
        case let .success(reply): pageState.exported = (URL(fileURLWithPath: reply.path), reply.summary(scope))
        case let .failure(err): actionError = "Export failed: \(err)"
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
        let byKey = pageState.snapshot?.byKey
        let detailKey = detailState.detail?.key
        let gone = held.filter { key in
            byKey?[key] == nil
                && detailKey != key
                && detailState.noteDrafts[key] == nil
                && !notesSaving.contains(key)
                && inflightNotes[key] == nil
        }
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
            detailState.noteDrafts[key] = nil
        } else {
            detailState.noteDrafts[key] = text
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
        guard let text = detailState.noteDrafts[key] else { return false }
        if notesSaving.contains(key) { notesQueued.insert(key); return false }
        let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
        if isNoChange(key, trimmed) { detailState.noteDrafts[key] = nil; return false }
        guard trimmed.utf8.count <= JobsClient.maxNoteBytes else { return false }
        notesSaving.insert(key)
        let saved = await saveNote(key, text)
        notesSaving.remove(key)
        if notesQueued.remove(key) != nil, detailState.noteDrafts[key] != nil {
            return await commitNote(key) || saved
        }
        return saved
    }

    /// How long a quit waits for open note drafts to be saved.
    static let quitFlushTimeout: TimeInterval = 5

    @ObservationIgnored private var flushOutstanding = 0

    /// Save every open note draft, waiting at most `timeout` seconds (a save already in flight counts).
    /// Returns the keys whose drafts are still unsaved: a save that failed, an oversized draft, or one
    /// still running at the deadline. The caller must not discard those silently (the app asks at quit).
    func flushNoteDrafts(timeout: TimeInterval = JobsModel.quitFlushTimeout) async -> [String] {
        let deadline = Date().addingTimeInterval(timeout)
        let keys = detailState.noteDrafts.keys.sorted()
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
        return detailState.noteDrafts.keys.sorted()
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
            if let draft = detailState.noteDrafts[key], draft.trimmingCharacters(in: .whitespacesAndNewlines) == trimmed {
                detailState.noteDrafts[key] = nil
            }
            if detailState.detail?.key == key {
                ownReplyKey = key
                detailState.detail = merged(j)
                ownReplyKey = nil
            }
            await applyWrite(j, ownNote: true)
            return true
        case let .failure(err):
            // The text that failed to save is not lost: it is the draft again unless a newer one was typed.
            if detailState.noteDrafts[key] == nil { detailState.noteDrafts[key] = trimmed }
            actionError = String(describing: err)
            return false
        }
    }

    /// A mark or note reply carries no description and no `resume` summary (only `jobs show` does); keep
    /// the ones already shown, so saving a job never turns its resumes into "no resume".
    private func merged(_ j: Job) -> Job {
        var out = j
        if out.description == nil { out.description = detailState.detail?.description }
        if out.resume == nil, detailState.detail?.key == out.key { out.resume = detailState.detail?.resume }
        return out
    }
}
