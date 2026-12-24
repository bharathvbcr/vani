#if !MAC_APP_STORE
import AppKit
import SwiftUI
import VaniApplyKit

extension Pane {
    /// The pane's id in `DemoCatalog`.
    var demoID: String { rawValue.lowercased() }
}

/// The models a demo drives: the app's own.
@MainActor
protocol DemoModels: AnyObject {
    var model: AppModel { get }
    var jobs: JobsModel { get }
    var audit: AuditModel { get }
    var pipeline: PipelineModel { get }
    var doctor: DoctorModel { get }
    var exclusions: ExclusionsEditor { get }
    var feedback: FeedbackCoordinator { get }
}

extension AppDelegate: DemoModels {}

/// The demo's side of the app: the control server, and what a demo drives through the models rather than through a
/// view's own state. A view whose state is private uses the modifiers in DemoSeam.swift instead.
@MainActor
final class DemoWiring: DemoDriving {
    private let app: any DemoModels
    let registry: DemoRegistry
    private let token = DemoRegistry.Token()
    private var server: DemoServer?
    /// Actions that started something asynchronous and have not finished.
    private var running = 0

    /// Stands in for the Studio on screen: its window needs a whole app to open.
    var editorInstead: (() -> ResumeStudioEditor?)?

    init(app: any DemoModels, registry: DemoRegistry) {
        self.app = app
        self.registry = registry
        wire()
    }

    /// Serves `root`'s socket. A demo nobody can drive is of no use, so a socket that cannot be had ends the app.
    func serve(_ root: DemoRoot) {
        let dispatcher = DemoDispatcher(registry: registry, driver: self, root: root)
        let server = DemoServer(path: root.socket.path) { await dispatcher.handle($0) }
        do { try server.start() } catch {
            FileHandle.standardError.write(Data("Vani Apply Demo: \((error as? DemoFailure)?.message ?? String(describing: error))\n".utf8))
            exit(74) // EX_IOERR
        }
        self.server = server
        DemoStage.begin()
    }

    func stop() { server?.stop() }

    // MARK: - DemoDriving

    private var model: AppModel { app.model }
    private var jobs: JobsModel { app.jobs }

    var pane: String { (model.pane ?? .home).demoID }
    func setPane(_ id: String) { if let p = Pane.allCases.first(where: { $0.demoID == id }) { model.pane = p } }

    var mainWindow: NSWindow? { registry.anchor("app.sidebar")?.window ?? NSApp.windows.first { $0.canBecomeMain && $0.title == "Vani Apply" } }

    /// The Studio on screen: the one for the open posting when there are two. A closed window keeps its views,
    /// and its editor, so neither the newest of them nor the first says which one a viewer sees.
    static func shownStudio(_ keys: [String], selected: String?, in registry: DemoRegistry) -> (key: String, window: NSWindow)? {
        let shown = keys.compactMap { key -> (key: String, window: NSWindow)? in
            guard let w = registry.anchor("studio.editor:" + key)?.window, w.isVisible else { return nil }
            return (key, w)
        }
        return shown.first { $0.key == selected } ?? shown.first
    }

    private var shownStudio: (key: String, window: NSWindow)? {
        Self.shownStudio(StudioWindows.shared.openEditors.map(\.key), selected: jobs.selection, in: registry)
    }

    var studioWindow: NSWindow? {
        guard let w = shownStudio?.window else { return nil }
        // Kept over the main window, at its size, as a child of it: a recording films the main window and its
        // children, so the Studio is in the picture and nothing behind it shows.
        if let main = mainWindow, w.parent !== main {
            main.addChildWindow(w, ordered: .above)
            w.setFrame(main.frame, display: true)
        }
        return w
    }

    var sheetDepth: Int {
        func depth(_ w: NSWindow?) -> Int {
            var n = 0, next = w?.attachedSheet
            while let s = next, n < 10 { n += 1; next = s.attachedSheet }
            return n
        }
        return depth(mainWindow) + depth(studioWindow)
    }

    var popoverShown: Bool { NSApp.windows.contains { $0.isVisible && String(describing: type(of: $0)).contains("Popover") } }

    var job: String? { jobs.selection }

    func selectJob(_ which: DemoValue?) throws {
        let listed = jobs.jobs
        let key: String
        switch which {
        case let .string(s)?:
            guard listed.contains(where: { $0.key == s }) else { throw DemoFailure(.badValue, "\(s.prefix(80)) is not in the list shown") }
            key = s
        case let .number(n)?:
            guard let i = Int(exactly: n), listed.indices.contains(i - 1) else { throw DemoFailure(.badValue, "the list shows \(listed.count) roles") }
            key = listed[i - 1].key
        default:
            if jobs.selection != nil { return }
            guard let first = listed.first else { throw DemoFailure(.notAvailable, jobs.error ?? "the list is empty") }
            key = first.key
        }
        jobs.selection = key
    }

    var busy: Bool {
        // A confirmation waiting for its answer is a surface, not work.
        (jobs.retriage.isBusy && jobs.retriage.confirming == nil) || (jobs.batch.isBusy && jobs.batch.confirming == nil)
            || (jobs.resume.isBusy && jobs.resume.confirming == nil) || (app.doctor.isBusy && app.doctor.confirming == nil)
            || jobs.cover.busy || jobs.loading || jobs.reconciling || jobs.exporting || app.pipeline.loading || app.pipeline.startingRun
            || app.pipeline.runInProgress || app.audit.loading || app.audit.saving || running > 0 || editor?.step != nil
    }

    var loading: Bool {
        switch model.pane ?? .home {
        case .jobs:
            // A failed read is an end too: the pane then shows why.
            (jobs.page == nil && jobs.error == nil) || jobs.loading
                || (jobs.selection != nil && jobs.detail?.key != jobs.selection && jobs.detailError == nil)
                || (jobs.showInsights && jobs.view != .pending && jobs.stats == nil && jobs.statsError == nil)
                || (jobs.showSearches && jobs.searchesLoading)
        case .home: (jobs.page == nil && jobs.error == nil) || (app.pipeline.status == nil && app.pipeline.error == nil)
        case .pipeline: app.pipeline.status == nil && app.pipeline.error == nil
        case .audit: app.audit.loading || (app.audit.session == nil && app.audit.loadError == nil)
        default: false
        }
    }

    var dialogAsked: Bool { app.feedback.currentAlert != nil || app.feedback.pendingConfirmation != nil || jobs.exported != nil }

    func clearDialogs() {
        app.feedback.cancelPending()
        app.feedback.dismissAlert()
        jobs.exported = nil
    }

    func quit() {
        let server = server
        // After the reply has gone out.
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.3) { NSApp.terminate(nil) }
        // Still here means AppKit put the quit off, and the reply has already said it would happen.
        DispatchQueue.global().asyncAfter(deadline: .now() + 5) { server?.stop(); exit(0) }
    }

    // MARK: - Model-backed entries

    private var editor: ResumeStudioEditor? {
        if let editorInstead { return editorInstead() }
        guard let key = shownStudio?.key else { return nil }
        return StudioWindows.shared.openEditors.first { $0.key == key }
    }
    /// The open posting, in full once it is read.
    private var openJob: Job? { jobs.selected }

    /// Runs an asynchronous action and counts it as work until it ends.
    private func start(_ work: @escaping @MainActor () async -> Void) {
        running += 1
        Task { await work(); running -= 1 }
    }

    /// Refuses with the reason the button for it is missing or greyed out.
    private static func need(_ why: String?) throws {
        if let why { throw DemoFailure(.notAvailable, why) }
    }

    private func surface(_ id: String, isOpen: @escaping () -> Bool, open: (() throws -> Bool)? = nil, close: (() -> Void)? = nil) {
        registry.mount(id, .surface(.init(isOpen: isOpen, open: open, close: close)), token)
    }

    /// `unless` is the button's own condition, asked at the time of the act: nil when a person could press it.
    private func action(_ id: String, unless why: @escaping () -> String? = { nil }, _ run: @escaping () -> Void) {
        registry.mount(id, .action({ try Self.need(why()); run() }), token)
    }
    private func control(_ id: String, _ c: DemoRegistry.Control) { registry.mount(id, .control(c), token) }

    private func bind<T>(_ get: @escaping @MainActor () -> T, _ set: @escaping @MainActor (T) -> Void) -> Binding<T> {
        // Read and written only from the dispatcher, which is on the main actor.
        Binding(get: { MainActor.assumeIsolated { UnsafeTransfer(get()) }.value }, set: { v in
            let t = UnsafeTransfer(v)
            MainActor.assumeIsolated { set(t.value) }
        })
    }

    /// A set of codes as comma separated text; empty clears it. `allowed` nil takes any name.
    private func codes(_ id: String, _ path: WritableKeyPath<JobFilter, Set<String>>, _ allowed: (() -> [String])? = nil) {
        let read = { (s: String) in Set(s.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }) }
        let text = { (names: Set<String>) in DemoValue.string(names.sorted().joined(separator: ",")) }
        control(id, .init(get: { [jobs] in text(jobs.filter[keyPath: path]) }, set: { [jobs] v in
            guard let s = v.string else { throw DemoFailure(.badValue, "use a comma separated string") }
            let names = read(s)
            if let allowed = allowed?(), let bad = names.subtracting(allowed + ["none"]).min() {
                throw DemoFailure(.badValue, "\(bad.prefix(60)) is not one of: \((allowed + ["none"]).joined(separator: ", "))")
            }
            jobs.filter[keyPath: path] = names
        }, canonical: { v in v.string.map { text(read($0)) } ?? v }))
    }

    /// An optional limit; null clears it.
    private func limit(_ id: String, _ path: WritableKeyPath<JobFilter, Int?>, _ range: ClosedRange<Double>) {
        control(id, .init(get: { [jobs] in jobs.filter[keyPath: path].map { .number(Double($0)) } ?? .number(0) }, set: { [jobs] v in
            guard let n = v.number, range.contains(n), let whole = Int(exactly: n) else {
                throw DemoFailure(.badValue, "use a whole number from 0 (off) to \(Int(range.upperBound))")
            }
            jobs.filter[keyPath: path] = whole == 0 ? nil : whole
        }))
    }

    /// One exclusion list as lines, checked as the field's own Add checks them; a refusal changes nothing.
    static func exclusions(_ editor: ExclusionsEditor, _ path: WritableKeyPath<ExclusionLists, [String]>,
                           _ cap: KeyPath<Exclusions, Int> = \.maxEntries) -> DemoRegistry.Control {
        func read(_ v: DemoValue) throws -> [String] {
            guard let s = v.string else { throw DemoFailure(.badValue, "use a string, one entry per line") }
            guard let saved = editor.saved else { throw DemoFailure(.notAvailable, "the exclusions are not read") }
            var list: [String] = []
            if let refused = ExclusionLists.add(s, to: &list, cap: saved[keyPath: cap], maxBytes: saved.maxEntryBytes) {
                throw DemoFailure(.badValue, refused)
            }
            return list
        }
        let text = { (list: [String]) in DemoValue.string(list.joined(separator: "\n")) }
        return .init(get: { text(editor.lists[keyPath: path]) }, set: { editor.lists[keyPath: path] = try read($0) },
                     canonical: { v in (try? read(v)).map(text) ?? v })
    }

    private func wire() {
        wireJobs()
        wireStudio()
        wireOthers()
    }

    private func wireJobs() {
        let jobs = jobs
        surface("jobs.insights", isOpen: { jobs.showInsights }, open: { jobs.showInsights = true; return true }, close: { jobs.showInsights = false })
        surface("jobs.searches", isOpen: { jobs.showSearches }, open: { jobs.showSearches = true; return true }, close: { jobs.showSearches = false })
        surface("jobs.detail", isOpen: { jobs.selection != nil && jobs.detail?.key == jobs.selection },
                open: { [self] in try selectJob(nil); return true }, close: { jobs.selection = nil })
        surface("jobs.selection", isOpen: { jobs.isMultiSelection }, open: {
            try Self.need(jobs.jobs.count < 2 ? "the list shows fewer than two roles" : nil)
            jobs.selectedKeys = Set(jobs.jobs.prefix(3).map(\.key))
            return jobs.isMultiSelection
        }, close: { jobs.selectedKeys = [] })
        surface("jobs.retriage.confirm", isOpen: { jobs.retriage.confirming != nil }, open: { [self] in
            let j = try needOpenJob()
            try Self.need(retriageBlocker(j))
            jobs.startRetriage(j)
            return true
        }, close: { jobs.retriage.dismissConfirmation() })
        surface("jobs.batch.confirm", isOpen: { jobs.batch.confirming != nil }, open: { [self] in
            try Self.need(batchBlocker())
            jobs.startBatchRetriage()
            return true
        }, close: { jobs.batch.dismissConfirmation() })
        surface("jobs.resume.confirm", isOpen: { jobs.resume.confirmingInJobs }, open: { [self] in
            let j = try needOpenJob()
            try Self.need(jobs.resumeBuildBlocker(for: j))
            jobs.startResume(j)
            return true
        }, close: { jobs.resume.dismissConfirmation() })

        control("jobs.view", .choice(bind({ jobs.view }, { jobs.view = $0 })))
        control("jobs.sort", .choice(bind({ jobs.sort }, { jobs.sort = $0 }), options: { JobSort.options(for: jobs.view).map { ($0.rawValue, $0) } }))
        control("jobs.query", .text(bind({ jobs.query }, { jobs.query = $0 })))
        control("jobs.insights.shown", .toggle(bind({ jobs.showInsights }, { jobs.showInsights = $0 })))
        control("jobs.searches.shown", .toggle(bind({ jobs.showSearches }, { jobs.showSearches = $0 })))
        control("jobs.hide_duplicates", .toggle(bind({ UserDefaults.standard.bool(forKey: "jobs.hidePossibleDuplicates") },
                                                     { UserDefaults.standard.set($0, forKey: "jobs.hidePossibleDuplicates") })))
        codes("jobs.filter.categories", \.categories) { Job.categoryOptions }
        codes("jobs.filter.fits", \.fits) { Job.roleFitOrder }
        codes("jobs.filter.work_modes", \.workModes) { Job.workModeOptions }
        codes("jobs.filter.sponsorships", \.sponsorships) { Job.sponsorshipOptions }
        codes("jobs.filter.seniorities", \.seniorities) { Job.seniorityOptions }
        codes("jobs.filter.countries", \.countries)
        codes("jobs.filter.states", \.states)
        codes("jobs.filter.areas", \.areas)
        limit("jobs.filter.min_salary", \.minSalary, 0...10_000_000)
        limit("jobs.filter.min_relevance", \.minRelevance, 0...100)
        limit("jobs.filter.max_age_days", \.maxAgeDays, 0...3650)
        control("jobs.filter.currency", .choice(bind({ jobs.filter.currency }, { jobs.filter.currency = $0 }), options: { Job.payCurrencies.map { ($0, $0) } }))
        control("jobs.filter.salary_listed", .toggle(bind({ jobs.filter.salaryListed }, { jobs.filter.salaryListed = $0 })))
        control("jobs.filter.open_only", .toggle(bind({ jobs.filter.openOnly }, { jobs.filter.openOnly = $0 })))
        control("jobs.filter.remote_only", .toggle(bind({ jobs.filter.remoteOnly }, { jobs.filter.setRemoteOnly($0) })))
        control("jobs.filter.or_remote", .toggle(bind({ jobs.filter.orRemote }, { jobs.filter.setOrRemote($0) })))

        // The toolbar's Refresh is never greyed out.
        action("jobs.reload") { jobs.reload() }
        // Allowed with nothing set, unlike the button: it is how a scenario starts from a known list.
        action("jobs.clear_filters") {
            jobs.clearFilter()
            jobs.query = ""
        }
        action("jobs.select_top", unless: { jobs.jobs.isEmpty ? "the list is empty" : nil }) { jobs.selectedKeys = Set(jobs.jobs.prefix(5).map(\.key)) }
        action("jobs.selection.clear", unless: { jobs.isMultiSelection ? nil : "several roles are not selected" }) { jobs.selectedKeys = [] }
        action("jobs.batch.start", unless: { [self] in batchBlocker() }) { jobs.startBatchRetriage() }
        action("jobs.batch.run", unless: {
            guard let plan = jobs.batch.confirming else { return "no cost is waiting to be confirmed" }
            let c = RetriageBatchPresentation.confirmation(for: plan, skipRead: jobs.batch.skipRead)
            return c.canConfirm ? nil : c.blockedReason ?? "this batch cannot be run"
        }) { jobs.batch.confirm() }
        action("jobs.retriage.run", unless: {
            guard let pending = jobs.retriage.confirming else { return "no cost is waiting to be confirmed" }
            let c = RetriagePresentation.confirmation(for: pending.dry)
            return c.canConfirm ? nil : c.blockedReason ?? "this posting cannot be re-triaged"
        }) { jobs.retriage.confirm() }
        action("resume.confirm", unless: {
            guard jobs.resume.confirmingInJobs, let pending = jobs.resume.confirming else { return "no cost is waiting to be confirmed" }
            let c = ResumeWords.confirmation(for: pending.dry, redraft: jobs.resume.activeRedraft)
            return c.canConfirm ? nil : c.blockedReason ?? "this resume cannot be built"
        }) { jobs.resume.confirm() }
        func onJob(_ id: String, unless why: @escaping @MainActor (Job) -> String? = { _ in nil }, _ run: @escaping @MainActor (Job) async -> Void) {
            registry.mount(id, .action({ [self] in
                let j = try needOpenJob()
                try Self.need(why(j))
                start { await run(j) }
            }), token)
        }
        onJob("jobs.save") { await jobs.toggle($0, .saved) }
        onJob("jobs.mark_applied") { await jobs.toggle($0, .applied) }
        onJob("jobs.hide") { await jobs.toggle($0, .hidden) }
        onJob("jobs.save_note", unless: { j in
            guard let draft = jobs.noteDrafts[j.key] else { return "the note has no unsaved change" }
            return draft.trimmingCharacters(in: .whitespacesAndNewlines).utf8.count > JobsClient.maxNoteBytes ? "the note is too long to save" : nil
        }) { await jobs.commitNote($0.key) }
        onJob("jobs.retriage.start", unless: { [self] in retriageBlocker($0) }) { jobs.startRetriage($0) }
        onJob("resume.build", unless: { jobs.resumeBuildBlocker(for: $0) }) { jobs.startResume($0) }
        onJob("resume.use", unless: { j in
            if let why = jobs.resumeCardHidden(for: j) { return why }
            guard case .available = jobs.resumeCard(for: j).use else { return "no saved version is waiting to be used" }
            return jobs.resume.blockedReason(for: j)
        }) { j in if case let .available(v) = jobs.resumeCard(for: j).use { jobs.resume.use(j, version: v) } }
        onJob("resume.open_studio", unless: { _ in
            jobs.resume.isAvailable && jobs.resume.openStudio != nil ? nil : "the Studio window cannot be opened from here"
        }) { jobs.openStudio($0) }
        onJob("cover.build", unless: { j in
            guard jobs.cover.available else { return "cover letters are not offered here" }
            return jobs.resumeCardHidden(for: j) ?? (jobs.cover.busy ? "a cover letter step is running" : nil)
        }) { jobs.cover.build($0) }
    }

    /// The posting the detail pane shows; with several selected it shows the selection instead.
    private func needOpenJob() throws -> Job {
        guard !jobs.isMultiSelection, let j = openJob else { throw DemoFailure(.notAvailable, "open one posting first") }
        return j
    }

    private func retriageBlocker(_ j: Job) -> String? {
        jobs.retriage.isAvailable ? jobs.retriage.blockedReason(for: j) : "re-triage is not offered here"
    }

    private func batchBlocker() -> String? {
        guard jobs.batch.isAvailable else { return "re-triage is not offered here" }
        guard jobs.isMultiSelection else { return "select several roles first" }
        return jobs.batch.blockedReason(for: jobs.selectedJobs)
    }

    private func wireStudio() {
        let jobs = jobs
        surface("studio", isOpen: { [self] in studioWindow != nil && editor.map { $0.loading != .loading } == true }, open: { [self] in
            let j = try needOpenJob()
            try Self.need(jobs.resume.isAvailable && jobs.resume.openStudio != nil ? nil : "the Studio window cannot be opened from here")
            jobs.openStudio(j)
            return true
        }, close: { [self] in
            // close(), not performClose: that would ask about unsaved edits, which in a demo are synthetic.
            if let w = studioWindow { w.parent?.removeChildWindow(w); w.close() }
        })
        for p in ResumeStudioEditor.RightPane.allCases {
            surface("studio." + p.rawValue.lowercased(), isOpen: { [self] in editor?.rightPane == p }, open: { [self] in
                try needEditor().rightPane = p
                return true
            })
        }
        surface("studio.redraft", isOpen: { [self] in editor?.isRedraftOpen == true }, open: { [self] in
            let e = try needEditor()
            try Self.need(e.redraftBlockedReason)
            e.openRedraft()
            return e.isRedraftOpen
        }, close: { [self] in editor?.closeRedraft() })
        control("studio.pane", .choice(bind({ [self] in editor?.rightPane ?? .page }, { [self] in editor?.rightPane = $0 })))
        control("studio.version", .choice(bind({ [self] in editor?.shownVersion ?? 0 }, { [self] v in
            if let editor { start { await editor.requestSwitch(to: v) } }
        }), options: { [self] in (editor?.versions ?? []).map { ("\($0.version)", $0.version) } }))
        func onEditor(_ id: String, unless why: @escaping @MainActor (ResumeStudioEditor) -> String?,
                      _ run: @escaping @MainActor (ResumeStudioEditor) async -> Void) {
            registry.mount(id, .action({ [self] in
                let e = try needEditor()
                try Self.need(why(e))
                start { await run(e) }
            }), token)
        }
        onEditor("studio.preview", unless: { $0.previewBlockedReason }) { await $0.preview() }
        onEditor("studio.fit", unless: { $0.fitBlockedReason }) { await $0.fit() }
        onEditor("studio.use", unless: { $0.useBlockedReason }) { $0.use() }
        onEditor("studio.revalidate", unless: { $0.canRevalidate ? nil : "there is nothing to revalidate" }) { $0.revalidate() }
        onEditor("studio.reset", unless: { $0.resetBlockedReason }) { await $0.requestReset() }
        onEditor("studio.refresh", unless: { $0.refreshBlockedReason }) { await $0.reload(version: $0.shownVersion, check: true, keepDraft: $0.isDirty) }
        onEditor("studio.redraft.run", unless: { e in
            e.isRedraftOpen ? e.redraftAskBlockedReason : "the Redraft sheet is not open"
        }) { $0.askRedraftCost() }
    }

    private func needEditor() throws -> ResumeStudioEditor {
        guard let e = editor else { throw DemoFailure(.notAvailable, "the Resume Studio is not open") }
        return e
    }

    /// Which of Connect, Reconnect and Disconnect the browser's row offers.
    static func chromeBlocker(connect: Bool, status: ChromeConnector.Status, supported: Bool) -> String? {
        guard supported else { return "Chrome cannot be connected from this build" }
        return switch status {
        case .browserNotFound: "Chrome is not installed"
        case .unsupportedInSandbox: "Chrome cannot be connected from this build"
        case .notConnected: connect ? nil : "Chrome is not connected"
        case .connected: connect ? "Chrome is already connected" : nil
        case .stale: nil
        }
    }

    private func wireOthers() {
        let model = model, jobs = jobs, pipeline = app.pipeline, doctor = app.doctor, audit = app.audit
        surface("setup", isOpen: { model.showOnboardingWizard }, open: { model.openOnboardingWizard(step: 0); return true },
                close: { model.showOnboardingWizard = false })
        let steps = ["watchlist", "target", "models", "verify"]
        for (i, name) in steps.enumerated() {
            surface("setup." + name, isOpen: { model.showOnboardingWizard && model.onboardingStep == i }, open: { model.onboardingStep = i; return true })
        }
        control("setup.step", .choice(bind({ model.onboardingStep }, { model.onboardingStep = $0 }), options: { steps.enumerated().map { ($0.element, $0.offset) } }))
        let closed = "the guided setup is not open"
        action("setup.next", unless: { !model.showOnboardingWizard ? closed : model.onboardingStep < steps.count - 1 ? nil : "this is the last step" }) {
            model.onboardingStep += 1
        }
        action("setup.back", unless: { !model.showOnboardingWizard ? closed : model.onboardingStep > 0 ? nil : "this is the first step" }) {
            model.onboardingStep -= 1
        }

        surface("pipeline.run", isOpen: { pipeline.runSheet != nil }, open: {
            try Self.need(pipeline.runBlocker)
            pipeline.openRunNow()
            return true
        }, close: { pipeline.runSheet = nil })
        surface("pipeline.doctor.confirm", isOpen: { doctor.confirming != nil }, open: {
            try Self.need(doctor.estimateBlockedReason)
            doctor.estimate()
            return true
        }, close: { doctor.dismissConfirmation() })
        control("pipeline.schedule.on", .toggle(bind({ model.scheduleStatus == .enabled }, { model.setScheduleEnabled($0) })))
        control("pipeline.doctor.budget", .number(bind({ doctor.budget }, { doctor.budget = $0 }), in: 0...100))
        action("pipeline.refresh", unless: { pipeline.loading ? "the status is being read" : nil }) { [self] in start { _ = await pipeline.refresh() } }
        action("pipeline.run.stop", unless: { pipeline.manualRun?.isRunning == true ? nil : "no run started here is going" }) { pipeline.stopRun() }
        action("pipeline.doctor.estimate", unless: { doctor.estimateBlockedReason }) { doctor.estimate() }
        action("pipeline.doctor.run", unless: {
            guard let plan = doctor.confirming else { return "no review is waiting to be confirmed" }
            return doctor.runBlocker(plan)
        }) { doctor.confirm() }
        action("home.refresh", unless: { jobs.loading || pipeline.loading ? "a refresh is running" : nil }) { [self] in
            jobs.reload()
            start { _ = await pipeline.refresh() }
            model.reload()
        }

        control("audit.options.disagree", .number(bind({ audit.disagree }, { audit.disagree = $0 }), in: 0...Double(AuditClient.maxDisagree)))
        control("audit.options.neighbours", .number(bind({ audit.neighbours }, { audit.neighbours = $0 }), in: 0...Double(AuditClient.maxNeighbours)))
        control("audit.options.engineering", .number(bind({ audit.engineering }, { audit.engineering = $0 }), in: 0...Double(AuditClient.maxEngineering)))
        action("audit.options.defaults", unless: { audit.defaultsBlockedReason }) { audit.useVaniDefaults() }
        action("audit.start", unless: { audit.drawBlockedReason }) { [self] in start { await audit.start() } }
        for v in AuditVerdict.allCases {
            action("audit." + v.rawValue, unless: { audit.verdictBlockedReason }) { [self] in start { await audit.choose(v) } }
        }

        control("browsers.chrome.extension_id", .text(bind({ model.extensionID }, { model.extensionID = $0 })))
        control("browsers.chrome.allow_unpacked", .toggle(bind({ model.allowUnpackedChromeExtension }, { model.allowUnpackedChromeExtension = $0 })))
        action("browsers.refresh") { model.refreshChrome(); model.refreshSafari() }
        func chrome(connect: Bool) -> String? {
            Self.chromeBlocker(connect: connect, status: model.chromeStatus[.chrome] ?? .notConnected, supported: ChromeConnector.isSupported)
        }
        action("browsers.chrome.connect", unless: { chrome(connect: true) }) { model.connect(.chrome) }
        action("browsers.chrome.disconnect", unless: { chrome(connect: false) }) { model.disconnect(.chrome) }
        control("settings.self_id.capture", .toggle(bind({ model.settings.captureSelfId }, { [self] on in start { await model.setCaptureSelfId(on) } })))
        let excluded = app.exclusions
        control("settings.exclusions.titles", Self.exclusions(excluded, \.titles))
        control("settings.exclusions.title_unless", Self.exclusions(excluded, \.titleUnless))
        control("settings.exclusions.companies", Self.exclusions(excluded, \.companies))
        control("settings.exclusions.locations", Self.exclusions(excluded, \.locations))
        control("settings.exclusions.only_locations", Self.exclusions(excluded, \.onlyLocations))
        control("settings.exclusions.descriptions", Self.exclusions(excluded, \.descriptions, \.maxDescriptions))
    }
}

/// Carries a value across `assumeIsolated`, which wants a Sendable result though it never leaves the thread.
private struct UnsafeTransfer<T>: @unchecked Sendable {
    let value: T
    init(_ v: T) { value = v }
}
#endif
