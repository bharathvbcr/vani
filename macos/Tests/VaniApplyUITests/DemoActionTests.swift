#if !MAC_APP_STORE
import AppKit
import XCTest
@testable import VaniApply
@testable import VaniApplyKit

/// `act` on a model-backed action answers as the button would: refused, with why, when it is missing or greyed
/// out. Fake `vani`s only, a bank in a temporary folder, and no browser connection is ever made.
@MainActor
final class DemoActionTests: StudioFakeCase {
    private final class Rig: DemoModels {
        let model: AppModel
        let jobs: JobsModel
        let audit: AuditModel
        let pipeline: PipelineModel
        let doctor: DoctorModel
        let exclusions: ExclusionsEditor
        let feedback = FeedbackCoordinator()
        init(model: AppModel, jobs: JobsModel, audit: AuditModel, pipeline: PipelineModel, doctor: DoctorModel) {
            self.model = model
            self.jobs = jobs
            self.audit = audit
            self.pipeline = pipeline
            self.doctor = doctor
            exclusions = ExclusionsEditor(client: { DraftSettings().exclusionsClient(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani")) },
                                          onSaved: {}, onStatusAnnouncement: { _ in })
        }
    }

    private struct App {
        let rig: Rig
        let registry: DemoRegistry
        let wiring: DemoWiring
        let dir: URL
        let jobsFake: JobsFixture
        func calls() -> [String] {
            ((try? String(contentsOf: dir.appendingPathComponent("calls.log"), encoding: .utf8)) ?? "").split(separator: "\n").map(String.init)
        }
        func put(_ name: String, _ text: String) throws { try Data(text.utf8).write(to: dir.appendingPathComponent(name)) }
    }

    private static let plan = """
    {"model":"claude-opus-5-5","runs_read":30,"boards_signaled":7,"drops_sampled":40,"seed":"2026-W46",\
    "worst_case_usd":1.2,"requests":{"boards":"b","drops":"d"},"sent":false}
    """
    private static let batchPlan = """
    {"batch":true,"dry_run":true,"model":"claude-sonnet-5-5","items":[{"key":"fx:alpha:1"},{"key":"fx:delta:4"}],\
    "estimate":{"input_tokens":2200,"typical_usd":0.008,"max_usd":0.03,"daily_cap_usd":30,"spent_usd":1,"remaining_usd":29,"cap_reached":false,"postings":2,"fit_at_max":2},\
    "estimate_unread":{"input_tokens":2200,"typical_usd":0.008,"max_usd":0.03,"daily_cap_usd":30,"spent_usd":1,"remaining_usd":29,"cap_reached":false,"postings":2,"fit_at_max":2}}
    """
    private static let retriageDry = """
    {"key":"fx:alpha:1","dry_run":true,"model":"claude-sonnet-5-5","estimate":{"input_tokens":1800,"typical_usd":0.0053,"max_usd":0.0164,\
    "daily_cap_usd":20,"spent_usd":1.25,"remaining_usd":18.75,"cap_reached":false}}
    """
    private static let resumeDry = """
    {"key":"fx:alpha:1","dry_run":true,"model":"claude-opus-5-5","opus_usable":true,"current":0,"budget":{"daily_cap_usd":20,"spent_usd":1,"remaining_usd":19},\
    "estimate":{"turns":2,"input_tokens":18400,"max_output_tokens":24000,"max_usd":0.42,"price_source":"rates","cap_reached":false}}
    """

    /// `wired` false is an app that has read nothing and was given no way to re-triage, build or review.
    private func app(wired: Bool = true, draw: String? = nil, statusWait: Bool = false) throws -> App {
        let jobsFake = try JobsFixture(self)
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("vani-demo-actions-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let script = """
        #!/bin/sh
        d='\(dir.path)'
        printf '%s\\n' "$*" >> "$d/calls.log"
        case " $* " in
        *" retriage "*" --batch "*|*" --batch "*" retriage "*) case " $* " in *" --dry-run "*) cat "$d/batch.json"; exit 0 ;; esac; exec sleep 5 ;;
        *" retriage "*) case " $* " in *" --dry-run "*) cat "$d/retriage.json"; exit 0 ;; esac; exec sleep 5 ;;
        *" resume build "*) case " $* " in *" --dry-run "*) cat "$d/resume.json"; exit 0 ;; esac; exec sleep 5 ;;
        *" doctor "*) case " $* " in *" --dry-run "*) cat "$d/plan.json"; exit 0 ;; *" --last "*) echo '{}'; exit 0 ;; esac; exec sleep 5 ;;
        *" audit answer "*) echo '{"key":"gh:a:1","verdict":"yes","stratum":"decile:1","p_select":0.5}'; exit 0 ;;
        *" audit "*) cat "$d/draw.json"; exit 0 ;;
        *" jobs show "*) for k; do :; done; printf '{"key":"%s","company":"Co","title":"T","status":"live"}\\n' "$k"; exit 0 ;;
        *" impressions "*) cat >/dev/null; echo '{"logged":1}'; exit 0 ;;
        *" status "*) \(statusWait ? "exec sleep 5" : "echo '{}'; exit 1") ;;
        esac
        exec sleep 5
        """
        let vani = dir.appendingPathComponent("vani")
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: vani.path)

        let store = BankStore(directory: dir.appendingPathComponent("bank", isDirectory: true))
        let model = AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false, loadDraftSettings: { _ in DraftSettings() })
        let runner = DraftRunner(vaniBinary: vani, key: { nil }, decisionKey: { nil })
        let list = jobsFake.dir.appendingPathComponent("vani")
        let client: () -> JobsClient = { JobsClient(vaniBinary: list, timeout: 10) }
        let jobs = wired
            ? JobsModel(client: client, retriage: { RetriageClient(runner: runner) }, resume: { ResumeStudioClient(runner: runner) },
                        cover: { CoverLetterClient(runner: runner, timeout: 10) }, bankStore: { store })
            : JobsModel(client: client)
        jobs.resume.openStudio = wired ? { _ in } : nil
        let suite = "vani-demo-actions-\(UUID().uuidString)"
        addTeardownBlock { UserDefaults.standard.removePersistentDomain(forName: suite) }
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        let audit = AuditModel(client: { AuditClient(jobs: JobsClient(vaniBinary: vani, timeout: 10)) }, defaults: defaults)
        let pipeline = PipelineModel(client: { PipelineClient(vaniBinary: vani, timeout: 10) },
                                     launcher: { ManualRunLauncher(runner: DraftRunner(vaniBinary: vani, keys: .noKey, decisionKey: { nil })) },
                                     defaults: defaults)
        let doctor = wired ? DoctorModel { DoctorClient(runner: runner, quickTimeout: 10, runTimeout: 10) } : DoctorModel(client: nil)
        let rig = Rig(model: model, jobs: jobs, audit: audit, pipeline: pipeline, doctor: doctor)
        let registry = DemoRegistry()
        let a = App(rig: rig, registry: registry, wiring: DemoWiring(app: rig, registry: registry), dir: dir, jobsFake: jobsFake)
        try a.put("batch.json", Self.batchPlan)
        try a.put("retriage.json", Self.retriageDry)
        try a.put("resume.json", Self.resumeDry)
        try a.put("plan.json", Self.plan)
        try a.put("draw.json", draw ?? #"{"seed":"2026-W43","blind":true,"picks":[{"key":"gh:a:1","stratum":"decile:1","p_select":0.5},{"key":"gh:a:2","stratum":"decile:2","p_select":0.25}]}"#)
        return a
    }

    private func eventually(_ what: String, _ done: () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(8)
        while !done() {
            guard Date() < deadline else { return XCTFail("timed out waiting for \(what)") }
            try await Task.sleep(for: .milliseconds(10))
        }
    }

    private func act(_ a: App, _ id: String, file: StaticString = #filePath, line: UInt = #line) {
        do { try XCTUnwrap(a.registry.action(id), id, file: file, line: line)() } catch { XCTFail("\(id): \(error)", file: file, line: line) }
    }

    private func refused(_ a: App, _ id: String, _ why: String, file: StaticString = #filePath, line: UInt = #line) {
        guard let run = a.registry.action(id) else { return XCTFail("\(id) is not registered", file: file, line: line) }
        XCTAssertThrowsError(try run(), id, file: file, line: line) { error in
            let f = error as? DemoFailure
            XCTAssertEqual(f?.code, .notAvailable, id, file: file, line: line)
            XCTAssertTrue(f?.message.contains(why) == true, "\(id) said \(f?.message ?? "\(error)")", file: file, line: line)
        }
    }

    /// Every action the wiring registers, with what it says in an app that has nothing for it to act on. Nil is a
    /// button that is never greyed out, or (the browser ones) one whose state is this Mac's: see the status table.
    private static let untouched: [String: String?] = [
        "jobs.reload": nil, "jobs.clear_filters": nil, "jobs.select_top": "empty", "jobs.selection.clear": "not selected",
        "jobs.batch.start": "not offered", "jobs.batch.run": "waiting to be confirmed", "jobs.retriage.run": "waiting to be confirmed",
        "resume.confirm": "waiting to be confirmed", "jobs.save": "open one posting", "jobs.mark_applied": "open one posting",
        "jobs.hide": "open one posting", "jobs.save_note": "open one posting", "jobs.retriage.start": "open one posting",
        "resume.build": "open one posting", "resume.use": "open one posting", "resume.open_studio": "open one posting",
        "cover.build": "open one posting",
        "studio.preview": "not open", "studio.fit": "not open", "studio.use": "not open", "studio.revalidate": "not open",
        "studio.reset": "not open", "studio.refresh": "not open", "studio.redraft.run": "not open",
        "setup.next": "not open", "setup.back": "not open",
        "pipeline.refresh": nil, "pipeline.run.stop": "no run", "pipeline.doctor.estimate": "no vani",
        "pipeline.doctor.run": "waiting to be confirmed", "home.refresh": nil,
        "audit.options.defaults": "already", "audit.start": "still loading", "audit.yes": "no posting", "audit.maybe": "no posting",
        "audit.no": "no posting", "audit.skip": "no posting",
        "browsers.refresh": nil, "browsers.chrome.connect": nil, "browsers.chrome.disconnect": nil,
    ]

    func testEveryActionIsInTheTableAndRefusesWithNothingToActOn() throws {
        let a = try app(wired: false)
        let registered = DemoCatalog.current.actions.map(\.id).filter { a.registry.action($0) != nil }
        XCTAssertEqual(Set(registered), Set(Self.untouched.keys), "a new action needs its condition and a row")
        for (id, why) in Self.untouched { if let why { refused(a, id, why) } }
        XCTAssertEqual(a.calls(), [], "a refused action runs nothing")
    }

    /// The surfaces the wiring opens itself say why too, rather than "cannot open now".
    func testModelSurfacesSayWhyTheyCannotOpen() throws {
        let a = try app(wired: false)
        for (id, why) in [("jobs.detail", "empty"), ("jobs.selection", "fewer than two"), ("jobs.retriage.confirm", "open one posting"),
                          ("jobs.batch.confirm", "not offered"), ("jobs.resume.confirm", "open one posting"), ("studio", "open one posting"),
                          ("studio.page", "not open"), ("studio.redraft", "not open"), ("pipeline.run", "not reported"),
                          ("pipeline.doctor.confirm", "no vani")] {
            let open = try XCTUnwrap(a.registry.surface(id)?.open, id)
            XCTAssertThrowsError(try open(), id) { XCTAssertTrue(($0 as? DemoFailure)?.message.contains(why) == true, "\(id): \($0)") }
        }
        XCTAssertEqual(a.calls(), [])
    }

    func testTheReasonReachesTheReply() async throws {
        let a = try app()
        let dispatcher = DemoDispatcher(registry: a.registry, driver: a.wiring, root: DemoRoot(url: a.dir), capture: nil)
        let token = DemoRegistry.Token()
        a.registry.mount("jobs", .surface(.init(isOpen: { true })), token)
        a.rig.model.pane = .jobs
        let reply = await dispatcher.handle(DemoRequest(op: "act", args: ["action": .string("jobs.select_top")]))
        guard case let .failure(f) = reply else { return XCTFail("\(reply)") }
        XCTAssertEqual(f.code, .notAvailable)
        XCTAssertTrue(f.message.contains("empty"), f.message)
    }

    /// The docs' own example is not in order, and the filter reads back sorted.
    func testAFilterSetInAnyOrderIsSet() async throws {
        _ = NSApplication.shared // set looks for the main window
        let a = try app()
        let dispatcher = DemoDispatcher(registry: a.registry, driver: a.wiring, root: DemoRoot(url: a.dir), capture: nil)
        dispatcher.limits = .init(mount: 1, open: 1, load: 10, step: 1)
        a.registry.mount("jobs", .surface(.init(isOpen: { true })), DemoRegistry.Token())
        a.rig.model.pane = .jobs
        for given in ["strong_fit,partial_fit", " partial_fit , strong_fit,", "strong_fit,strong_fit,partial_fit"] {
            let reply = await dispatcher.handle(DemoRequest(op: "set", args: ["control": .string("jobs.filter.fits"), "value": .string(given)]))
            guard case .success = reply else { return XCTFail("\(given): \(reply)") }
            XCTAssertEqual(a.rig.jobs.filter.fits, ["strong_fit", "partial_fit"])
        }
        // A scenario starts by clearing, set or not.
        for _ in 0..<2 {
            act(a, "jobs.clear_filters")
            XCTAssertTrue(a.rig.jobs.filter.isEmpty)
        }
    }

    /// A demo's schedule switch is the ordinary one, though its agent is left alone like a second copy's.
    func testTheScheduleSwitchIsOrdinaryInADemo() throws {
        let model = try app().rig.model
        XCTAssertTrue(model.agentLeftAlone)
        let elsewhere = PipelineStatus.Daemon(running: true, pid: 7)
        let real = model.scheduleToggle(daemon: elsewhere, demo: false), off = model.scheduleToggle(daemon: elsewhere, demo: true)
        XCTAssertFalse(real.isEnabled)
        XCTAssertFalse(off.isOn)
        XCTAssertTrue(off.isEnabled)
        XCTAssertEqual(off.headline, "Off")
        model.setScheduleEnabled(true, demo: true)
        let on = model.scheduleToggle(daemon: nil, demo: true)
        XCTAssertTrue(on.isOn)
        XCTAssertEqual(on.headline, "Keeping the schedule")
        XCTAssertEqual(on.tone, .normal)
        model.setScheduleEnabled(false, demo: true)
        XCTAssertFalse(model.scheduleToggle(daemon: nil, demo: true).isOn)
    }

    func testJobActionsRunWhenTheirButtonsCanBePressed() async throws {
        let a = try app()
        let jobs = a.rig.jobs
        await jobs.refresh()
        act(a, "jobs.select_top")
        XCTAssertEqual(jobs.selectedKeys.count, JobsFixture.roles.count)
        refused(a, "jobs.save", "open one posting")
        act(a, "jobs.batch.start")
        try await eventually("the batch cost") { jobs.batch.confirming != nil }
        refused(a, "jobs.batch.start", "Another")
        act(a, "jobs.batch.run")
        XCTAssertNil(jobs.batch.confirming)
        refused(a, "jobs.batch.run", "waiting to be confirmed")
        jobs.batch.cancel()
        act(a, "jobs.selection.clear")
        XCTAssertTrue(jobs.selectedKeys.isEmpty)
        jobs.query = "x"
        act(a, "jobs.clear_filters")
        XCTAssertEqual(jobs.query, "")

        jobs.selection = "fx:alpha:1"
        try await eventually("the posting") { jobs.detail?.key == "fx:alpha:1" }
        refused(a, "jobs.batch.start", "select several")
        refused(a, "jobs.save_note", "no unsaved change")
        jobs.editNote("fx:alpha:1", String(repeating: "a", count: JobsClient.maxNoteBytes + 1))
        refused(a, "jobs.save_note", "too long")
        try a.jobsFake.echoNoteWrites("fx:alpha:1")
        jobs.editNote("fx:alpha:1", "call them")
        act(a, "jobs.save_note")
        try await eventually("the note") { a.jobsFake.calls().contains { $0.hasPrefix("jobs note") } }
        for id in ["jobs.save", "jobs.mark_applied", "jobs.hide"] { act(a, id) }
        try await eventually("three marks") { a.jobsFake.calls().filter { $0.hasPrefix("jobs mark") }.count == 3 }
        act(a, "resume.open_studio")
    }

    func testRetriageAndResumeConfirmationsRunOnlyOnceAsked() async throws {
        let a = try app()
        let jobs = a.rig.jobs
        await jobs.refresh()
        jobs.selection = "fx:alpha:1"
        try await eventually("the posting") { jobs.detail?.key == "fx:alpha:1" }

        refused(a, "resume.use", "no saved version")
        act(a, "jobs.retriage.start")
        try await eventually("the re-triage cost") { jobs.retriage.confirming != nil }
        refused(a, "jobs.retriage.start", "Another re-triage")
        act(a, "jobs.retriage.run")
        refused(a, "jobs.retriage.run", "waiting to be confirmed")
        jobs.retriage.cancel()
        try await eventually("the re-triage to stop") { !jobs.retriage.isBusy }

        act(a, "resume.build")
        try await eventually("the resume cost") { jobs.resume.confirming != nil }
        refused(a, "resume.build", "A resume step is running")
        refused(a, "cover.build", "A resume step is running")
        act(a, "resume.confirm")
        refused(a, "resume.confirm", "waiting to be confirmed")
        jobs.resume.cancel()
        try await eventually("the build to stop") { !jobs.resume.isBusy }

        act(a, "cover.build")
        try await eventually("the letter to start") { jobs.cover.busy }
        refused(a, "cover.build", "cover letter step is running")
        try await eventually("the letter to end") { !jobs.cover.busy }
    }

    func testSetupAuditDoctorAndRefreshRunWhenAvailable() async throws {
        let a = try app()
        let model = a.rig.model, audit = a.rig.audit, doctor = a.rig.doctor
        model.openOnboardingWizard(step: 0)
        refused(a, "setup.back", "first step")
        act(a, "setup.next")
        XCTAssertEqual(model.onboardingStep, 1)
        act(a, "setup.back")
        model.onboardingStep = 3
        refused(a, "setup.next", "last step")

        await audit.start()
        refused(a, "audit.start", "still has postings")
        try await eventually("the card") { audit.card != nil }
        audit.disagree = 3
        act(a, "audit.options.defaults")
        refused(a, "audit.options.defaults", "already")
        act(a, "audit.yes")
        try await eventually("the answer") { a.calls().contains { $0.hasPrefix("audit answer") } }

        act(a, "pipeline.doctor.estimate")
        refused(a, "pipeline.doctor.estimate", "already being priced")
        try await eventually("the price") { doctor.confirming != nil }
        doctor.budget = 0
        refused(a, "pipeline.doctor.run", "budget")
        doctor.budget = 2
        act(a, "pipeline.doctor.run")
        refused(a, "pipeline.doctor.run", "waiting to be confirmed")
        doctor.cancel()

        for id in ["pipeline.refresh", "home.refresh", "jobs.reload", "browsers.refresh"] { act(a, id) }
    }

    func testAnEmptyDrawOffersAnotherAndAFailedOneToo() async throws {
        for draw in [#"{"seed":"2026-W43","blind":true,"picks":[]}"#, #"{"error":"labels unreadable"}"#] {
            let a = try app(draw: draw)
            await a.rig.audit.start()
            act(a, "audit.start")
            try await eventually("the second draw") { a.calls().filter { $0.hasPrefix("audit ") }.count == 2 }
        }
    }

    func testRefreshIsRefusedWhileOneRuns() async throws {
        let a = try app(statusWait: true)
        let reading = Task { await a.rig.pipeline.refresh() }
        try await eventually("the read to start") { a.rig.pipeline.loading }
        refused(a, "pipeline.refresh", "being read")
        refused(a, "home.refresh", "a refresh is running")
        reading.cancel()
        _ = await reading.value
    }

    func testTheStudioButtonsGateTheirActions() async throws {
        let a = try app()
        let r = try rig()
        a.wiring.editorInstead = { r.editor }
        refused(a, "studio.preview", "Loading")
        refused(a, "studio.reset", "not known")
        await r.editor.open()
        refused(a, "studio.fit", "Nothing changed")
        refused(a, "studio.revalidate", "nothing to revalidate")
        refused(a, "studio.redraft.run", "not open")
        act(a, "studio.preview")
        try await eventually("the preview") { r.calls().contains { $0.contains(" render ") } && r.editor.step == nil }
        act(a, "studio.refresh")
        try await eventually("the refresh") { r.calls().filter { $0.contains(" show ") }.count >= 2 && r.editor.step == nil }
        act(a, "studio.use")
        try await eventually("the use") { r.calls().contains { $0.contains(" use ") } && !r.resume.isBusy }

        r.editor.openRedraft()
        XCTAssertTrue(r.editor.isRedraftOpen)
        try r.put("dry.json", Self.resumeDry)
        act(a, "studio.redraft.run")
        try await eventually("the redraft cost") { r.resume.confirming != nil }
        refused(a, "studio.redraft.run", "already shown")
        r.editor.closeRedraft()

        // Last: it leaves unfitted edits, which grey out Use.
        act(a, "studio.reset")
        try await eventually("the base choice") { r.editor.isDirty }
        refused(a, "studio.use", "Fit your edits")
    }

    func testBrowserRowButtons() {
        typealias Status = ChromeConnector.Status
        let table: [(Status, connect: Bool, disconnect: Bool)] = [
            (.browserNotFound, false, false), (.unsupportedInSandbox, false, false), (.notConnected, true, false),
            (.connected, false, true), (.stale(reason: "moved"), true, true),
        ]
        for (status, connect, disconnect) in table {
            XCTAssertEqual(DemoWiring.chromeBlocker(connect: true, status: status, supported: true) == nil, connect, "\(status)")
            XCTAssertEqual(DemoWiring.chromeBlocker(connect: false, status: status, supported: true) == nil, disconnect, "\(status)")
            XCTAssertNotNil(DemoWiring.chromeBlocker(connect: true, status: status, supported: false), "\(status)")
            XCTAssertNotNil(DemoWiring.chromeBlocker(connect: false, status: status, supported: false), "\(status)")
        }
    }
}
#endif
