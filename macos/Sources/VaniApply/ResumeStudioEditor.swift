import Foundation
import Observation
import VaniApplyKit

/// The Resume Studio window's model, one per job window. It shows one version of the job's resume, holds
/// the owner's draft of it, and runs the steps that need vani: `show` (the versions, the editor's pool, the
/// posting's keywords), `render` (a page to look at, nothing saved) and `render --fit` (a new "edited"
/// version). It owns no rule: the draft and its checks are `ResumeDraft` (VaniApplyKit), what Go refuses is
/// shown in `ResumeWords`' sentences, and "Use for this job" and "Revalidate" go through the card's own
/// `ResumeStudioModel`, the one owner of those two steps (one step at a time app-wide, vani's build lock).
///
/// The draft is never lost to a step: a failed Preview or Fit leaves it as it was, a reload that would
/// replace it (a version switch, a reset, a close) asks first (`pending`).
@MainActor
@Observable
final class ResumeStudioEditor {
    enum Loading: Equatable {
        case loading
        case loaded
        /// `show` failed and there is nothing to show yet.
        case failed(ResumeFailure)
    }

    /// The one step this window is running. `fitting(cancelling:)`: Stop was pressed and vani is being ended.
    enum Step: Equatable {
        case loading
        case previewing
        case fitting(cancelling: Bool)
    }

    /// What the owner was about to do that would replace the draft, waiting on Discard or Keep editing.
    enum Pending: Equatable {
        case switchTo(Int)
        case reset
        case close
    }

    struct PDFPreview: Equatable {
        var version: Int
        var data: Data
    }

    /// An unfitted render, read from the file vani left and already deleted (it held the header).
    struct HTMLPreview: Equatable {
        var id: Int
        var page: String
        var checks: ResumeChecks
        var notes: [String]
    }

    let key: String
    private let resume: ResumeStudioModel

    /// The posting this window is for: the one it was opened with, else what the Jobs list or detail holds now
    /// (a window restored at launch finds it once the list has loaded).
    var job: Job? { opened ?? resume.studioJobs[key] ?? resume.candidate(key) }
    private let opened: Job?
    private(set) var loading: Loading = .loading
    private(set) var shown: ResumeShown?
    /// The version the draft was made from (and the one Fit builds on), nil for a job with none yet.
    private(set) var shownVersion: Int?
    private(set) var pool: ResumePool?
    private(set) var seed: ResumeDraft?
    private(set) var draft: ResumeDraft?
    /// Why the shown version's choice could not become a draft, when it could not.
    private(set) var selectionProblem: String?
    private(set) var step: Step?
    /// The last step's failure, as vani said it. Shown until the next step or Dismiss.
    private(set) var failure: ResumeFailure?
    /// What Go refused, put on the row it names (or on the page).
    private(set) var remoteIssues: [ResumeDraft.Issue] = []
    /// A sentence about what just happened ("v5 saved: ...").
    private(set) var notice: String?
    /// Why the last edit was refused.
    private(set) var editNote: String?
    private(set) var pdf: PDFPreview?
    private(set) var html: HTMLPreview?
    /// Why the shown version's PDF could not be drawn.
    private(set) var previewError: String?
    var pending: Pending?
    /// Discard was chosen for a close: the window may now close without asking again.
    private(set) var closeApproved = false

    // The right pane's three views, the comparison, the coverage and the hand-off, and the redraft form. The
    // extension at the end of this file runs them; they are set only there.
    enum RightPane: String, CaseIterable, Identifiable {
        case page = "Page", coverage = "Coverage", versions = "Versions"
        var id: String { rawValue }
    }

    /// A comparison of two stored versions: running, read, or refused (never an empty "no difference").
    enum Comparison: Equatable {
        case loading(from: Int, to: Int)
        case loaded(ResumeDiff)
        case failed(from: Int, to: Int, ResumeFailure)
    }

    enum CoverageState: Equatable {
        case idle
        case loading(version: Int?)
        case loaded(ResumeCoverage)
        case failed(ResumeFailure)
    }

    /// Sending the terms no bullet covers to the career session: ask which (a dry run), then confirm, then write.
    enum HandOff: Equatable {
        case idle
        case asking
        case confirming(ResumeGaps)
        case sending(ResumeGaps)
        case done(ResumeGaps)
        case failed(ResumeFailure)
    }

    var rightPane: RightPane = .page
    private(set) var comparison: Comparison?
    /// What Make current said, or why it failed.
    private(set) var versionsNote: String?
    private(set) var versionsFailure: ResumeFailure?
    private(set) var coverage: CoverageState = .idle
    private(set) var handOff: HandOff = .idle
    /// The bullet a coverage hit was clicked on: the outline marks and scrolls to it. `selectionTick` changes on every
    /// click so clicking the same bullet again scrolls again.
    private(set) var selectedBullet: String?
    private(set) var selectionTick = 0
    /// The Redraft sheet: its fields stay across a refusal, so the owner corrects them in place.
    var redraftForm = ResumeRedraftForm()
    private(set) var isRedraftOpen = false

    // Bookkeeping no view reads: not observed, so changing it never redraws anything.
    @ObservationIgnored private var generation = 0
    @ObservationIgnored private var htmlCount = 0
    @ObservationIgnored private var flag = CancelFlag()
    @ObservationIgnored private var panelFlag = CancelFlag()
    @ObservationIgnored private var compareGen = 0
    @ObservationIgnored private var coverageGen = 0
    @ObservationIgnored private var handOffGen = 0

    init(key: String, resume: ResumeStudioModel, job: Job?) {
        self.key = key
        self.resume = resume
        self.opened = job
    }

    // MARK: Words for the window

    var title: String {
        guard let name = jobName else { return "Resume Studio" }
        return "Resume — \(name)"
    }

    /// "Company, Role", nil when the posting is not known or has neither.
    var jobName: String? {
        guard let job else { return nil }
        let name = [job.company, job.title].filter { !$0.isEmpty }.joined(separator: ", ")
        return name.isEmpty ? nil : name
    }

    var failureText: ResumeFailureText? { failure.flatMap { ResumeWords.failure($0) } }

    /// The shown version's record (without its choice, which is the draft's seed).
    var version: ResumeVersion? {
        guard let shownVersion else { return nil }
        return shown?.versions.first { $0.version == shownVersion }
    }

    var versions: [ResumeVersion] { shown?.versions.sorted { $0.version > $1.version } ?? [] }

    var keywordTerms: [String] { shown?.keywords.map(\.term) ?? [] }

    /// What the top bar is not sure of, from `show` itself: never silent.
    var warnings: [String] {
        guard let shown else { return [] }
        var out: [String] = []
        if let e = shown.versionsError, !e.isEmpty { out.append("Not every saved version could be read (\(ResumeWords.clipped(e))). The list may be incomplete.") }
        if let e = shown.checkError, !e.isEmpty {
            out.append("Your knowledge base could not be checked (\(ResumeWords.clipped(e))), so no version is treated as vouched for and editing is paused.")
        }
        if let e = shown.keywordsError, !e.isEmpty { out.append("The posting's keywords could not be read (\(ResumeWords.clipped(e))).") }
        if let e = selectionProblem { out.append(e) }
        if let detail = eligibilityDetail { out.append("v\(shownVersion ?? 0) is not vouched for: \(detail)") }
        return out
    }

    /// The version's eligibility in words: fresh when this `show` checked it, as built otherwise.
    var eligibilityWord: ResumeCheckWord? {
        guard let v = version else { return nil }
        let fresh = (shown?.eligibilityChecked ?? false) && v.eligibility != nil && !checkFailed
        return ResumeWords.eligibility(eligibilityState(v), fresh: fresh)
    }

    /// `show` could not run its check (no pool either): whatever a version says, none is vouched for.
    private var checkFailed: Bool { !(shown?.checkError ?? "").isEmpty }

    /// The state to word and to gate Use on: the fresh verdict, else what was recorded when the version was
    /// built, and `unknown` whenever the check could not run, so a check that did not run is never a pass.
    private func eligibilityState(_ v: ResumeVersion) -> String {
        checkFailed ? "unknown" : (v.eligibility?.state ?? v.checks.eligibility)
    }

    var fitWord: ResumeCheckWord? { version.map { ResumeWords.fit($0.checks.fit) } }

    /// "2 pages", "pages not known".
    var pagesWord: String? { version.map { ResumeWords.pagesPhrase($0.pages) } }

    /// rkb's own note about the page ("cut ~2 lines"), as it said it.
    var noteLine: String? { version?.notes.first.map { ResumeWords.clipped($0, 140) } }

    var costWord: String? { ResumeWords.costChip(version?.cost) }

    var sourceWord: String? { version.map { ResumeWords.source($0.source) } }

    /// "Resume_<Company>.pdf", the file Save PDF As offers.
    var suggestedFileName: String { ResumeWords.resumeFileName(company: job?.company ?? "") }

    // MARK: The draft

    var isDirty: Bool { draft != nil && draft != seed }

    var isFitting: Bool {
        if case .fitting? = step { return true }
        return false
    }

    var issues: [ResumeDraft.Issue] { (draft?.issues(pool: pool) ?? []) + remoteIssues }

    var blockingIssues: [ResumeDraft.Issue] { issues.filter(\.blocking) }

    func issues(for target: ResumeDraft.Issue.Target) -> [ResumeDraft.Issue] { issues.filter { $0.target == target } }

    /// The sections whose order may change (see `ResumePool.reorderableSections`).
    var reorderable: Set<String> { pool?.reorderableSections ?? [] }

    /// Why the outline cannot be edited right now, nil when it can.
    var editBlockedReason: String? {
        if draft == nil {
            return loading == .loading ? "Loading…" : (selectionProblem ?? "There is no choice to edit yet.")
        }
        if pool == nil { return "Editing is paused: your knowledge base could not be checked, so what may go where is not known." }
        switch step {
        case .loading?: return "Loading…"
        case .fitting?: return "A fit is running."
        default: return nil
        }
    }

    var canEdit: Bool { editBlockedReason == nil }

    /// A line count for a bullet, only while the draft is exactly the fitted version (a count on a moved or
    /// swapped bullet would be a guess).
    func lines(for bulletID: String) -> Int? {
        guard !isDirty, let v = version, v.checks.fit == "passed" || v.checks.fit == "soft" else { return nil }
        return v.fitLines[bulletID]
    }

    func candidates(in place: ResumeDraft.Place) -> [(bullet: ResumePool.Bullet, hits: [String])] {
        guard let draft, let pool else { return [] }
        let terms = keywordTerms
        let all = draft.candidates(in: place, pool: pool).map { ($0, ResumeKeywordHits.hits(in: $0.text, terms: terms)) }
        // Bullets that answer more of the posting first; the pool's order among equals.
        return all.enumerated().sorted { a, b in
            a.element.1.count != b.element.1.count ? a.element.1.count > b.element.1.count : a.offset < b.offset
        }.map { (bullet: $0.element.0, hits: $0.element.1) }
    }

    func addableEntries(in section: String) -> [ResumePool.Entry] {
        guard let draft, let pool else { return [] }
        return draft.addableEntries(in: section, pool: pool)
    }

    /// Run one edit on the draft. Nothing is sent anywhere; Go's refusal for the old draft is cleared (it was
    /// about a page that no longer is).
    @discardableResult
    func mutate(_ body: (inout ResumeDraft, ResumePool) -> String?) -> String? {
        if let reason = editBlockedReason {
            editNote = reason
            return reason
        }
        guard var d = draft, let pool else { return nil }
        let refusal = body(&d, pool)
        draft = d
        remoteIssues = []
        editNote = refusal
        return refusal
    }

    func setIncluded(_ id: String, _ on: Bool, in place: ResumeDraft.Place) {
        mutate { $0.setIncluded(id, on, in: place, pool: $1) }
    }

    func moveGroup(in place: ResumeDraft.Place, from: Int, toOffset: Int) {
        mutate { d, p in d.moveGroup(in: place, from: from, toOffset: toOffset, pool: p); return nil }
    }

    func addBullet(_ id: String, to place: ResumeDraft.Place) { mutate { $0.addBullet(id, to: place, pool: $1) } }

    func swapBullet(_ old: String, for new: String, in place: ResumeDraft.Place) { mutate { $0.swapBullet(old, for: new, in: place, pool: $1) } }

    func addEntry(_ id: String, to section: String) { mutate { $0.addEntry(id, to: section, pool: $1) } }

    func removeEntry(_ id: String) { mutate { d, _ in d.removeEntry(id); return nil } }

    func canMoveEntry(_ id: String, by delta: Int) -> Bool {
        draft?.canMoveEntry(id, by: delta) ?? false
    }

    func moveEntry(_ id: String, by delta: Int) { mutate { d, _ in d.moveEntry(id, by: delta); return nil } }

    func canMoveSection(_ title: String, by delta: Int) -> Bool {
        guard let draft, let pool else { return false }
        return draft.canMoveSection(title, by: delta, among: pool.reorderableSections)
    }

    func moveSection(_ title: String, by delta: Int) {
        mutate { d, p in d.moveSection(title, by: delta, among: p.reorderableSections); return nil }
    }

    func setOverride(_ field: ResumeOverrideField, _ value: String, entry id: String) {
        mutate { d, _ in d.setOverride(field, value, entry: id); return nil }
    }

    // MARK: Loading

    /// Open the window: every version, with the fresh check and the pool (`show`, up to a minute).
    func open() async {
        await reload(version: nil, check: true)
    }

    /// Ask vani for the job's resumes. `check: false` reads the stored files only (5 s): the versions and the
    /// asked-for version's choice, with the verdicts and the pool of the last full `show` carried over, since
    /// switching versions changes neither the knowledge base nor the posting. `keepDraft` refreshes the list
    /// and leaves the owner's draft and preview alone.
    func reload(version: Int?, check: Bool, keepDraft: Bool = false) async {
        guard let client = resume.makeClient() else {
            loading = .failed(ResumeFailure(code: "config", message: "Vani Apply has no way to run vani in this window."))
            return
        }
        generation += 1
        let gen = generation
        flag = CancelFlag()
        let cancel = flag, key = key
        step = .loading
        let result = await BlockingWork.value { client.show(key, version: version, check: check, cancellation: cancel) }
        guard gen == generation else { return }
        step = nil
        switch result {
        case let .success(s):
            await apply(s, check: check, keepDraft: keepDraft, generation: gen)
        case let .failure(f):
            if shown == nil { loading = .failed(f) } else { failure = f }
        case .cancelled:
            if shown == nil { loading = .failed(ResumeFailure(code: "cancelled", message: "Stopped before anything was shown.")) }
        }
    }

    private func apply(_ incoming: ResumeShown, check: Bool, keepDraft: Bool, generation gen: Int) async {
        var s = incoming
        if !check, let old = shown {
            s.pool = old.pool
            s.eligibilityChecked = old.eligibilityChecked
            s.checkError = old.checkError
            if s.keywords.isEmpty { s.keywords = old.keywords }
            for i in s.versions.indices {
                if let o = old.versions.first(where: { $0.version == s.versions[i].version }) { s.versions[i].eligibility = o.eligibility }
            }
        }
        shown = s
        pool = ResumePool(s.pool)
        guard !keepDraft else {
            loading = .loaded
            return
        }
        let meta = s.version > 0 ? s.versions.first { $0.version == s.version } : nil
        shownVersion = meta?.version
        selectionProblem = nil
        var next: ResumeDraft?
        if let meta {
            next = ResumeDraft.parse(selection: meta.selection, pool: pool)
            if next == nil { selectionProblem = "v\(meta.version)'s saved choice could not be read, so it cannot be edited here." }
        } else if let base = pool?.base {
            next = ResumeDraft.parse(selection: base, pool: pool)
            if next == nil { selectionProblem = "Your base selection could not be read, so there is nothing to start from." }
        }
        seed = next
        draft = next
        remoteIssues = []
        html = nil
        editNote = nil
        loading = .loaded
        await loadPDF(generation: gen)
    }

    private func loadPDF(generation gen: Int) async {
        pdf = nil
        previewError = nil
        guard let v = version, let path = v.pdfPath, let sha = v.pdfSHA256, !sha.isEmpty else { return }
        let result = await BlockingWork.run { try ResumeBinding.loadPDF(path: path, sha256: sha) }
        guard gen == generation else { return }
        switch result {
        case let .success(data): pdf = PDFPreview(version: v.version, data: data)
        case let .failure(e): previewError = "v\(v.version)'s PDF cannot be shown: " + UserFacingErrorMapper.map(e).message
        }
    }

    // MARK: Replacing the draft

    /// Switch the shown version. With unsaved edits it waits for Discard or Keep editing.
    func requestSwitch(to version: Int) async {
        guard version != shownVersion, !isFitting else { return }
        if isDirty {
            pending = .switchTo(version)
            return
        }
        await reload(version: version, check: false)
    }

    /// Why "Reset to base" is greyed out.
    var resetBlockedReason: String? {
        if pool?.base == nil { return "Your base selection is not known: the knowledge base could not be checked." }
        return isFitting ? "A fit is running." : nil
    }

    var refreshBlockedReason: String? { step == nil ? nil : "A step of this window is running." }

    /// Start over from the owner's base selection (the pool's `base`).
    func requestReset() async {
        guard !isFitting else { return }
        guard pool?.base != nil else {
            editNote = "Your base selection is not known (the knowledge base could not be checked)."
            return
        }
        if isDirty {
            pending = .reset
            return
        }
        performReset()
    }

    private func performReset() {
        guard let pool, let base = ResumeDraft.parse(selection: pool.base, pool: pool) else {
            editNote = "Your base selection could not be read."
            return
        }
        draft = base
        remoteIssues = []
        html = nil
        editNote = nil
    }

    /// The window's close button: true when it may close now. With unsaved edits it asks first.
    func requestClose() -> Bool {
        if closeApproved || !isDirty {
            shutdown()
            return true
        }
        pending = .close
        return false
    }

    /// Discard was chosen: do what was waiting.
    func confirmPending() async {
        guard let p = pending else { return }
        pending = nil
        switch p {
        case let .switchTo(v):
            await reload(version: v, check: false)
        case .reset:
            performReset()
        case .close:
            closeApproved = true
        }
    }

    func keepEditing() { pending = nil }

    /// The window is closing: stop what is running. A page vani left for Preview is deleted by the step
    /// that reads it, which runs whether or not anyone is still looking.
    func shutdown() {
        generation += 1
        flag.set()
        panelFlag.set()
        compareGen += 1
        coverageGen += 1
        handOffGen += 1
        if step != nil { step = nil }
        StudioWindows.shared.forget(key: key)
    }

    // MARK: Preview and Fit

    private func editData() -> Data? {
        guard let draft else { return nil }
        do { return try draft.editJSON() } catch {
            failure = ResumeFailure(code: "bad_edit", message: "the edit could not be written: \(UserFacingErrorMapper.map(error).message)")
            return nil
        }
    }

    /// Why Preview cannot run now.
    var previewBlockedReason: String? {
        if let r = editBlockedReason { return r }
        if step != nil { return "Another step of this window is running." }
        if let first = blockingIssues.first { return first.message }
        if resume.isBusy { return "Another resume step is running. Wait for it to finish." }
        return nil
    }

    /// Why Fit cannot run now.
    var fitBlockedReason: String? {
        if let r = previewBlockedReason { return r }
        if !isDirty, let v = version, v.hasPDF { return "Nothing changed since v\(v.version) was fitted." }
        return nil
    }

    /// Render the draft without fitting it: a page to look at, nothing saved, no model.
    func preview() async {
        guard previewBlockedReason == nil, let client = resume.makeClient(), let edit = editData(), resume.claimRender() else { return }
        generation += 1
        let gen = generation
        flag = CancelFlag()
        let cancel = flag, key = key
        step = .previewing
        rightPane = .page
        failure = nil
        notice = nil
        let result = await BlockingWork.value { client.renderPreview(key, edit: edit, cancellation: cancel) }
        resume.releaseRender()
        switch result {
        case let .success(rendered):
            // Read and delete the page now, whatever became of the window: it holds the header.
            let path = rendered.htmlPath
            let page = await BlockingWork.run { try ResumePreviewFile.take(path: path) }
            guard gen == generation else { return }
            step = nil
            switch page {
            case let .success(text):
                htmlCount += 1
                html = HTMLPreview(id: htmlCount, page: text, checks: rendered.checks, notes: rendered.notes)
            case let .failure(e):
                failure = ResumeFailure(code: "render", message: UserFacingErrorMapper.map(e).message)
            }
        case let .failure(f):
            guard gen == generation else { return }
            step = nil
            fail(f)
        case .cancelled:
            guard gen == generation else { return }
            step = nil
        }
    }

    /// Fit the draft in Chrome and save it as a new version made from the shown one (`render --fit`, up to
    /// 275 s, no model), then show that version.
    func fit() async {
        guard fitBlockedReason == nil, let client = resume.makeClient(), let edit = editData(), resume.claimRender() else { return }
        generation += 1
        let gen = generation
        flag = CancelFlag()
        let cancel = flag, key = key, from = shownVersion
        step = .fitting(cancelling: false)
        rightPane = .page
        failure = nil
        notice = nil
        let result = await BlockingWork.value { client.renderFit(key, edit: edit, from: from, cancellation: cancel) }
        resume.releaseRender()
        switch result {
        case let .success(saved):
            // The version exists whether or not this window is still open: tell the card.
            await resume.noteSaved(key: key, saved: saved)
            guard gen == generation else { return }
            step = nil
            notice = ResumeWords.savedLine(saved)
            pending = nil
            await reload(version: saved.version.version, check: true)
            if shownVersion != saved.version.version {
                // The version is saved; only the look at it failed. The draft stays as it is.
                notice = ResumeWords.savedLine(saved) + " This window could not reload it: close and reopen it to see it."
            }
        case let .failure(f):
            guard gen == generation else { return }
            step = nil
            fail(f)
        case .cancelled:
            guard gen == generation else { return }
            step = nil
            // A version saved a moment before the stop is kept (vani writes it on a context a stop does not
            // end): look, and leave the draft alone.
            await reload(version: shownVersion, check: false, keepDraft: true)
        }
    }

    /// Stop what is running (the child gets SIGTERM and is reaped).
    func stop() {
        switch step {
        case .previewing?: flag.set()
        case .fitting?:
            flag.set()
            step = .fitting(cancelling: true)
        default: break
        }
    }

    func dismissFailure() {
        failure = nil
        remoteIssues = []
    }

    /// Show the saved version's PDF again, not the unfitted render.
    func showSaved() { html = nil }

    /// A refusal from Go, on the row it names when it names one: a quoted id the draft holds.
    private func fail(_ f: ResumeFailure) {
        failure = f
        remoteIssues = []
        guard let text = ResumeWords.failure(f), let draft else { return }
        var targets: [ResumeDraft.Issue.Target] = []
        for s in draft.sections {
            for b in s.bullets where f.message.contains("\"\(b.id)\"") { targets.append(.bullet(b.id)) }
            for e in s.entries {
                if f.message.contains("\"\(e.id)\"") { targets.append(.entry(e.id)) }
                for b in e.bullets where f.message.contains("\"\(b.id)\"") { targets.append(.bullet(b.id)) }
            }
        }
        guard f.code == "ineligible" || f.code == "bad_edit" || f.code == "pages" || f.code == "figures" || f.code == "lint" else { return }
        remoteIssues = (targets.isEmpty ? [.page] : targets).map { ResumeDraft.Issue(target: $0, message: text.message) }
    }

    // MARK: Use, Revalidate (the card's own steps)

    /// What "Use for this job" does for the shown version, from its fresh states.
    var useAction: ResumeUseAction {
        guard let v = version else { return .none }
        return ResumeCardPresentation.useAction(ResumeSummary(current: v.version, used: v.used ? v.version : 0, versions: 1, pages: v.pages,
                                                              fit: v.checks.fit, eligibility: eligibilityState(v), source: v.source))
    }

    /// Why Use cannot run now; nil when it can.
    var useBlockedReason: String? {
        if isDirty { return "Fit your edits to save them as a version first. Use works on a saved version." }
        if let step { return step == .loading ? "Loading…" : "A step of this window is running." }
        guard let job, resume.isAvailable else { return "This job is not in the Jobs list right now. Select it there and open the Studio again." }
        if let reason = resume.blockedReason(for: job) { return reason }
        switch useAction {
        case .none: return "There is no saved version to use yet. Fit your draft first."
        case let .inUse(v): return "v\(v) is already in use for this job."
        case let .blocked(_, reason, _): return reason
        case .available: return nil
        }
    }

    /// Revalidate is what the version needs: it is out of date or was not checked, and nothing is unsaved.
    var canRevalidate: Bool {
        guard !isDirty, step == nil, let job, resume.blockedReason(for: job) == nil else { return false }
        if case .blocked(_, _, .revalidate) = useAction { return true }
        return false
    }

    func use() {
        guard useBlockedReason == nil, let job, let v = shownVersion else { return }
        resume.use(job, version: v)
    }

    func revalidate() {
        guard canRevalidate, let job, let v = shownVersion else { return }
        resume.revalidate(job, version: v)
    }

    /// The card's step for this job ended (used, revalidated, built): look again. A new version made while
    /// the draft is clean is shown; with unsaved edits the list is refreshed and the draft kept.
    func phaseChanged(_ phase: ResumeStudioModel.Phase) async {
        guard phase.key == key else { return }
        switch phase {
        case .estimating, .confirming:
            if resume.confirmationHost == .studio { isRedraftOpen = true }
        case .building:
            // The build runs in the window's status band, where it can be stopped; the sheet gets out of the way.
            if resume.confirmationHost == .studio { isRedraftOpen = false }
        case let .failed(_, failure):
            // A refusal of the redraft itself (the instruction, the scope, the model's reply) opens the form again
            // with what the owner typed, the refusal on it, so it is corrected in place.
            if resume.confirmationHost == .studio, Self.redraftCodes.contains(failure.code) { isRedraftOpen = true }
        case .used:
            await reload(version: shownVersion, check: true, keepDraft: isDirty)
        case let .built(_, saved):
            isRedraftOpen = false
            if isDirty {
                await reload(version: shownVersion, check: false, keepDraft: true)
                notice = ResumeWords.savedLine(saved) + " Your edits here are unchanged."
            } else {
                await reload(version: saved.version.version, check: true)
                notice = ResumeWords.savedLine(saved)
            }
        default:
            break
        }
    }

    // MARK: Files

    enum FileFailure: Error, Equatable {
        case none
        case message(String)
        var text: String {
            switch self {
            case .none: "This version has no PDF: its layout was never fitted to pages."
            case let .message(m): m
            }
        }
    }

    /// The shown version's PDF, checked against the hash vani reported. Save PDF As, Open in Preview and
    /// Reveal all start here.
    func pdfBytes() async -> Result<Data, FileFailure> {
        guard let v = version, let path = v.pdfPath, let sha = v.pdfSHA256, !sha.isEmpty else { return .failure(.none) }
        let result = await BlockingWork.run { try ResumeBinding.loadPDF(path: path, sha256: sha) }
        switch result {
        case let .success(d): return .success(d)
        case let .failure(e): return .failure(.message(UserFacingErrorMapper.map(e).message))
        }
    }

    /// A copy for Preview.app (a temporary copy under the owner's file name; the store's own file is not opened).
    func previewCopy() async -> Result<URL, FileFailure> {
        switch await pdfBytes() {
        case let .failure(f): return .failure(f)
        case let .success(data):
            let name = suggestedFileName
            switch await BlockingWork.run({ try ResumeStore.previewCopy(name: name, data: data) }) {
            case let .success(url): return .success(url)
            case let .failure(e): return .failure(.message(UserFacingErrorMapper.map(e).message))
            }
        }
    }

    /// The PDF's path, for Reveal in Finder, when the shown version has a PDF that is still there.
    var pdfURL: URL? {
        guard let path = version?.pdfPath, FileManager.default.fileExists(atPath: path) else { return nil }
        return URL(fileURLWithPath: path)
    }

    var hasPDF: Bool { version?.hasPDF ?? false }
}

// MARK: - Redraft, versions, coverage

extension ResumeStudioEditor {
    /// The codes that mean the redraft itself was refused: the form opens again with the refusal on it.
    static let redraftCodes: Set<String> = ["bad_instruction", "bad_scope", "scope", "redraft"]

    /// Why the bullet rows say "ends with a one-word line", from the shown version's fit note; only while the
    /// draft is exactly the fitted version (as a line count is).
    var orphanBullets: Set<String> {
        guard !isDirty, let v = version, v.checks.fit == "passed" || v.checks.fit == "soft" else { return [] }
        return ResumeOrphans.ids(inNotes: v.notes, bullets: v.bullets)
    }

    /// Why a version is out of date, naming the bullets (a figure rkb no longer verifies among them).
    var eligibilityDetail: String? {
        guard let v = version, !checkFailed else { return nil }
        return ResumeWords.eligibilityDetail(v.eligibility)
    }

    // MARK: Redraft

    /// What the redraft may be scoped to or lock: the shown version's own sections and entries.
    var redraftTargets: ResumeRedraftTargets? { ResumeRedraftTargets.of(selection: version?.selection, pool: pool) }

    /// Why Redraft cannot be asked for now; nil when it can. A redraft starts from the version as saved.
    var redraftBlockedReason: String? {
        guard let v = version else { return "There is no saved version to redraft yet. Fit your draft first, or build one from the Jobs tab." }
        if pool == nil { return "Redrafting is paused: your knowledge base could not be checked, so what the model may fill is not known." }
        if isDirty { return "Fit or discard your edits first: a redraft starts from v\(v.version) as saved, so it would not use them." }
        if let step { return step == .loading ? "Loading…" : "A step of this window is running." }
        guard let job, resume.isAvailable else { return "This job is not in the Jobs list right now. Select it there and open the Studio again." }
        if let reason = resume.blockedReason(for: job) { return reason }
        if redraftTargets == nil { return "v\(v.version) has no section Vani can redraft." }
        return nil
    }

    /// Why the form cannot be sent yet, in sentences (the instruction's length, every section locked).
    var redraftProblems: [String] { redraftTargets.map { redraftForm.problems($0) } ?? [] }

    /// Why "Estimate cost…" is greyed out.
    var redraftAskBlockedReason: String? {
        let phase = resume.phase.key == key ? resume.phase : .idle
        if case .estimating = phase { return "Asking already." }
        if resume.confirmingInStudio(key) != nil { return "The cost is already shown." }
        // The editor's own estimate step makes `redraftBlockedReason` say another step is running: that is this one.
        let ourOwnStep = switch phase {
        case .estimating, .confirming, .failed: true
        default: false
        }
        if let r = redraftBlockedReason, !ourOwnStep { return r }
        return redraftProblems.first
    }

    func openRedraft() {
        guard redraftBlockedReason == nil, let targets = redraftTargets else { return }
        // What the last form named may not be on this version: drop it rather than send a name Go will refuse.
        switch redraftForm.scope {
        case .whole: break
        case let .section(t): if !targets.sections.contains(where: { $0.title == t }) { redraftForm.scope = .whole }
        case let .entry(id): if targets.section(containingEntry: id) == nil { redraftForm.scope = .whole }
        }
        redraftForm.locked.formIntersection(targets.sections.map(\.title))
        if resume.phase.key == key, case .failed = resume.phase { resume.dismiss() }
        isRedraftOpen = true
    }

    /// Close the sheet. A cost that was asked for and not confirmed is dropped: nothing was spent.
    func closeRedraft() {
        if resume.phase.key == key {
            switch resume.phase {
            case .estimating, .confirming: resume.cancel()
            case .failed: resume.dismiss()
            default: break
            }
        }
        isRedraftOpen = false
    }

    /// Ask what the redraft would cost (a dry run: no model, nothing spent). The confirmation is shown in this
    /// window's sheet, and Build is only there.
    func askRedraftCost() {
        guard redraftBlockedReason == nil, let job, let targets = redraftTargets, let from = shownVersion,
              redraftForm.problems(targets).isEmpty else { return }
        resume.start(job, redraft: redraftForm.request(from: from, targets: targets), host: .studio)
    }

    // MARK: Versions

    var versionRows: [ResumeVersionRow] { ResumeVersions.rows(shown?.versions ?? []) }

    /// What the comparison says, with the pool's wording where it has it.
    var comparisonView: ResumeDiffView? {
        guard case let .loaded(d) = comparison else { return nil }
        return ResumeDiffPresentation.make(d, pool: pool, versions: shown?.versions ?? [])
    }

    func clearComparison() {
        compareGen += 1
        comparison = nil
    }

    /// `to` against `from`: what changed from one stored version to the other (stored files only).
    func compare(from: Int, to: Int) async {
        guard let client = resume.makeClient() else { return }
        compareGen += 1
        let gen = compareGen, key = key, cancel = panelFlag
        comparison = .loading(from: from, to: to)
        let result = await BlockingWork.value { client.diff(key, from: from, to: to, cancellation: cancel) }
        guard gen == compareGen else { return }
        switch result {
        case let .success(d): comparison = .loaded(d)
        case let .failure(f): comparison = .failed(from: from, to: to, f)
        case .cancelled: comparison = nil
        }
    }

    /// A version against the one it was made from.
    func compareWithParent(_ version: Int) async {
        guard let parent = shown?.versions.first(where: { $0.version == version })?.parent, parent >= 1 else { return }
        await compare(from: parent, to: version)
    }

    /// Why Make current cannot run for `version`; nil when it can.
    func makeCurrentBlockedReason(_ version: Int) -> String? {
        if shown?.versions.first(where: { $0.version == version })?.current == true { return "v\(version) already is the current version." }
        if step != nil { return step == .loading ? "Loading…" : "A step of this window is running." }
        if resume.isBusy { return "Another resume step is running: it may move the current version itself. Wait for it to finish." }
        return nil
    }

    /// Make a stored version the current one: the one this window shows and a redraft starts from. Nothing is
    /// deleted and the version in use does not change.
    func makeCurrent(_ version: Int) async {
        guard makeCurrentBlockedReason(version) == nil, let client = resume.makeClient() else { return }
        versionsNote = nil
        versionsFailure = nil
        let key = key, cancel = panelFlag
        let result = await BlockingWork.value { client.makeCurrent(key, version: version, cancellation: cancel) }
        switch result {
        case let .success(r):
            versionsNote = r.changed
                ? "v\(r.version) is now the current version" + (r.previous.map { " (it was v\($0))." } ?? ".")
                : "v\(r.version) already was the current version. Nothing changed."
            await resume.onChange(key)
            await reload(version: shownVersion, check: false, keepDraft: isDirty)
        case let .failure(f):
            versionsFailure = f
        case .cancelled:
            break
        }
    }

    func dismissVersionsMessage() {
        versionsNote = nil
        versionsFailure = nil
    }

    // MARK: Coverage

    var coverageView: ResumeCoverageView? {
        guard case let .loaded(c) = coverage else { return nil }
        return ResumeCoveragePresentation.make(c, pool: pool, dirty: isDirty)
    }

    /// The coverage on screen belongs to another version than the shown one (a version was switched to).
    var coverageIsStale: Bool {
        guard case let .loaded(c) = coverage else { return false }
        return c.version != shownVersion
    }

    /// Measure the shown version (the base selection when the job has none). One pool read, no model.
    func loadCoverage(force: Bool = false) async {
        if !force, case .loaded = coverage, !coverageIsStale { return }
        guard let client = resume.makeClient() else { return }
        coverageGen += 1
        let gen = coverageGen, key = key, version = shownVersion, cancel = panelFlag
        coverage = .loading(version: version)
        let result = await BlockingWork.value { client.coverage(key, version: version, cancellation: cancel) }
        guard gen == coverageGen else { return }
        switch result {
        case let .success(c): coverage = .loaded(c)
        case let .failure(f): coverage = .failed(f)
        case .cancelled: coverage = .idle
        }
    }

    /// A coverage hit was clicked: show that bullet's row in the outline. The coverage is of the saved version, so
    /// the bullet may not be in an edited draft.
    func select(bullet id: String) {
        let present = draft?.sections.contains { s in
            s.bullets.contains { $0.id == id } || s.entries.contains { $0.bullets.contains { $0.id == id } }
        } ?? false
        guard present else {
            editNote = "That bullet is not on the page you are editing (it is on v\(shownVersion ?? 0) as saved)."
            return
        }
        editNote = nil
        selectedBullet = id
        selectionTick += 1
    }

    // MARK: Hand-off to the career session

    /// The version `gaps` measures is the current one, which may not be the one on screen.
    var handOffNote: String? {
        guard let current = shown?.current, current > 0, let shownVersion, shownVersion != current else { return nil }
        return "The hand-off uses the current version, v\(current), not the v\(shownVersion) on screen."
    }

    /// Which terms would go (a dry run: nothing is written), for the owner to confirm.
    func startHandOff() async {
        guard let client = resume.makeClient() else { return }
        handOffGen += 1
        let gen = handOffGen, key = key, cancel = panelFlag
        handOff = .asking
        let result = await BlockingWork.value { client.gaps(key, dryRun: true, cancellation: cancel) }
        guard gen == handOffGen else { return }
        switch result {
        case let .success(g): handOff = .confirming(g)
        case let .failure(f): handOff = .failed(f)
        case .cancelled: handOff = .idle
        }
    }

    /// The owner confirmed the terms: write them for the career session.
    func confirmHandOff() async {
        guard case let .confirming(dry) = handOff, !dry.terms.isEmpty, let client = resume.makeClient() else { return }
        handOffGen += 1
        let gen = handOffGen, key = key, cancel = panelFlag
        handOff = .sending(dry)
        let result = await BlockingWork.value { client.gaps(key, dryRun: false, cancellation: cancel) }
        guard gen == handOffGen else { return }
        switch result {
        case let .success(g): handOff = .done(g)
        case let .failure(f): handOff = .failed(f)
        case .cancelled: handOff = .idle
        }
    }

    func dismissHandOff() {
        handOffGen += 1
        handOff = .idle
    }
}
