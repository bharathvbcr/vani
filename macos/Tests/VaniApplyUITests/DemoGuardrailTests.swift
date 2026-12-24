#if !MAC_APP_STORE
import XCTest
@testable import VaniApply
@testable import VaniApplyKit

/// Every part of the app a viewer can open has a demo id, and every demo id is wired or listed as pending.
/// A new pane, sheet, popover, dialog, window or picker fails here until `sites` names its id.
@MainActor
final class DemoGuardrailTests: XCTestCase {
    // MARK: what is not wired yet

    /// Catalog ids no view or model mounts yet; the `catalog` op reports them unmounted. Wire one with a modifier
    /// from DemoSeam.swift and take it off this list; the test fails while a wired id is still here.
    private static let pendingSurfaces: Set<String> = []
    private static let pendingControls: Set<String> = []
    private static let pendingActions: Set<String> = []

    /// Ids mounted from a computed string, which the source scan cannot read.
    private static let computed: Set<String> = Set(
        ResumeStudioEditor.RightPane.allCases.map { "studio." + $0.rawValue.lowercased() }
            + ["watchlist", "target", "models", "verify"].map { "setup." + $0 }
            + AuditVerdict.allCases.map { "audit." + $0.rawValue })

    // MARK: every presentation and picker

    /// File, a piece of the call (its line or the next), and the catalog id it is driven by.
    private static let sites: [(file: String, call: String, id: String)] = [
        ("ActivityView.swift", "\"Clear activity log?\"", "activity.clear"),
        ("AnswersView.swift", "$confirmDelete", "answers.delete"),
        ("AnswersView.swift", "$editing", "answers.edit"),
        ("AnswersView.swift", "$adding", "answers.add"),
        ("AnswersView.swift", ".sheet(isPresented: $drafting", "answers.draft"),
        ("AnswersView.swift", "$deduping", "answers.duplicates"),
        ("AnswersView.swift", "Picker(\"Kind\"", "answers.add.kind"),
        ("ApplyKitView.swift", "$drafting", "jobs.draft"),
        ("ApplyKitView.swift", "$showingSaved", "jobs.resumes"),
        ("AuditView.swift", "$showDrawOptions", "audit.options"),
        ("DoctorViews.swift", "doctor.confirming", "pipeline.doctor.confirm"),
        ("DoctorViews.swift", "$showingReport", "pipeline.doctor.report"),
        ("DuplicatesSheet.swift", "$confirming", "answers.duplicates.merge"),
        ("DuplicatesSheet.swift", "Picker(\"Keep row\"", "answers.duplicates.keep"),
        ("DuplicatesSheet.swift", "Picker(\"Answer\"", "answers.duplicates.answer"),
        ("InsightsView.swift", "$scatterMode", "jobs.insights.scatter.mode"),
        ("InsightsView.swift", "$layoutMode", "jobs.insights.layout"),
        ("JobsView.swift", "Picker(\"Sort\"", "jobs.sort"),
        ("JobsView.swift", "jobs.retriage.confirming", "jobs.retriage.confirm"),
        ("JobsView.swift", "jobs.resume.confirmingInJobs", "jobs.resume.confirm"),
        ("JobsView.swift", "jobs.batch.confirming", "jobs.batch.confirm"),
        ("JobsView.swift", "$askTopTriage", "jobs.triage.top"),
        ("JobsView.swift", ".popover(isPresented: $open", "jobs.location"),
        ("ModelSettingsView.swift", ".sheet(item: $sheet)", "settings.models.catalog"),
        ("ModelSettingsView.swift", "decisionProvider", "settings.models.decision_provider"),
        ("ModelSettingsView.swift", "llmProvider", "settings.models.llm_provider"),
        ("ModelSettingsView.swift", "Picker(wf.label", "settings.models.workflow_provider"),
        ("OnboardingWizardSheet.swift", "$customATS", "setup.ats"),
        ("PipelineView.swift", "$pipeline.runSheet", "pipeline.run"),
        ("PipelineView.swift", "$allBoards", "pipeline.run.all_boards"),
        ("ProviderEditorSheet.swift", "$template", "settings.models.provider.template"),
        ("ProviderEditorSheet.swift", "$draft.api", "settings.models.provider.api"),
        ("ResumeStudioPanels.swift", "$editor.rightPane", "studio.pane"),
        ("ResumeStudioPanels.swift", "redraftForm.scope", "studio.redraft.scope"),
        ("ResumeStudioViews.swift", "isRedraftOpen", "studio.redraft"),
        ("ResumeStudioViews.swift", "Picker(\"Version\"", "studio.version"),
        ("ResumeStudioViews.swift", "SwapPopover", "studio.swap"),
        ("ResumeViews.swift", "$confirmDeleteLetter", "jobs.cover.delete"),
        ("SettingsView.swift", "\"Clear all ", "settings.bank.clear"),
        ("VaniApplyApp.swift", "WindowGroup(\"Resume Studio\"", "studio"),
        ("VaniApplyApp.swift", "$model.showOnboardingWizard", "setup"),
    ]

    /// Presentations with no demo id on purpose, and why.
    private static let exceptions: [(file: String, call: String, why: String)] = [
        ("AuditView.swift", "\"Audit\",", "an error alert: a demo has no failure to show"),
        ("FeedbackCoordinator.swift", "currentAlert", "an error alert; the dispatcher closes it"),
        ("FeedbackCoordinator.swift", "pendingConfirmation", "an undo question the app asks by itself; the dispatcher cancels it"),
        ("JobsView.swift", "\"Jobs\",", "an error alert"),
        ("JobsView.swift", "\"Exported to Excel\"", "follows jobs.export; the dispatcher closes it"),
        ("ResumeStudioViews.swift", "pendingTitle", "the discard question; a demo closes the Studio without it"),
        ("SettingsView.swift", "Picker(\"Anthropic account\"", "names an account of the owner; a demo has one placeholder"),
        ("SettingsView.swift", ".fileImporter(", "a system file panel, which a demo never opens"),
        ("SettingsView.swift", "pendingImport.map", "follows the file panel a demo never opens"),
    ]

    // MARK: scan

    private static let sources = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
        .appendingPathComponent("Sources/VaniApply")

    private func files() throws -> [(name: String, text: String)] {
        let found = try FileManager.default.contentsOfDirectory(at: Self.sources, includingPropertiesForKeys: nil).filter { $0.pathExtension == "swift" }
        XCTAssertGreaterThan(found.count, 20, "the scan found no app to check")
        return try found.sorted { $0.path < $1.path }.map { ($0.lastPathComponent, try String(contentsOf: $0, encoding: .utf8)) }
    }

    private static func matches(_ pattern: String, in text: String) throws -> [String] {
        let re = try NSRegularExpression(pattern: pattern)
        return re.matches(in: text, range: NSRange(text.startIndex..., in: text)).compactMap { Range($0.range(at: 1), in: text).map { String(text[$0]) } }
    }

    private static func presentations(_ text: String) -> [String] {
        let lines = text.components(separatedBy: "\n").map { $0.trimmingCharacters(in: .whitespaces) }
        let call = #"\.(sheet|popover|confirmationDialog|alert|fileImporter|fileExporter|fullScreenCover|inspector)\(|(^|[^A-Za-z.])(WindowGroup|Picker)\("#
        return lines.indices.filter { !lines[$0].hasPrefix("//") && lines[$0].range(of: call, options: .regularExpression) != nil }
            .map { lines[$0] + " " + (lines.indices.contains($0 + 1) ? lines[$0 + 1] : "") }
    }

    private func wired() throws -> Set<String> {
        var ids = Self.computed
        for (name, text) in try files() where name != "DemoSeam.swift" {
            ids.formUnion(try Self.matches(#"\.demo(?:Surface|Choice|Toggle|Text|Number|Action|Anchor|Region)\((?:[^"\n]*\? )?"([a-z0-9_.]+)""#, in: text))
            if name == "DemoWiring.swift" {
                ids.formUnion(try Self.matches(#"\b(?:surface|action|control|codes|limit|onJob|onEditor)\("([a-z0-9_.]+)""#, in: text).filter { !$0.hasSuffix(".") })
            }
        }
        return ids
    }

    func testEveryPaneHasASurfaceAndIsMounted() throws {
        let text = try String(contentsOf: Self.sources.appendingPathComponent("VaniApplyApp.swift"), encoding: .utf8)
        for p in Pane.allCases {
            XCTAssertEqual(DemoCatalog.current.surface(p.demoID)?.kind, .pane, "\(p) needs a pane in the demo catalog")
            XCTAssertTrue(text.contains(".demoSurface(\"\(p.demoID)\")"), "\(p) is not mounted")
        }
        XCTAssertEqual(DemoCatalog.current.surfaces.filter { $0.kind == .pane }.count, Pane.allCases.count)
    }

    func testEveryPresentationHasAnId() throws {
        let c = DemoCatalog.current
        let rows = Self.sites.map { (file: $0.file, call: $0.call) } + Self.exceptions.map { (file: $0.file, call: $0.call) }
        var used = [Int](repeating: 0, count: rows.count)
        for (name, text) in try files() where !name.hasPrefix("Demo") {
            for site in Self.presentations(text) {
                let hits = rows.indices.filter { rows[$0].file == name && site.contains(rows[$0].call) }
                XCTAssertEqual(hits.count, 1, "\(name): \(site.prefix(140)) needs exactly one row in sites (with a demo id from the catalog) or in exceptions (with a reason)")
                hits.forEach { used[$0] += 1 }
            }
        }
        for i in rows.indices { XCTAssertEqual(used[i], 1, "\(rows[i].file) \(rows[i].call): the row matches \(used[i]) calls") }
        for s in Self.sites { XCTAssertTrue(c.surface(s.id) != nil || c.control(s.id) != nil, "\(s.id) is not in the catalog") }
        for e in Self.exceptions { XCTAssertGreaterThan(e.why.count, 10) }
    }

    func testEveryIdIsWiredOrPending() throws {
        let c = DemoCatalog.current, wired = try wired()
        let all = Set(c.surfaces.map(\.id) + c.controls.map(\.id) + c.actions.map(\.id) + c.anchors.map(\.id))
        XCTAssertEqual(wired.subtracting(all).sorted(), [], "wired ids the catalog does not have")
        for (what, ids, pending) in [("surface", c.surfaces.map(\.id), Self.pendingSurfaces), ("control", c.controls.map(\.id), Self.pendingControls),
                                     ("action", c.actions.map(\.id), Self.pendingActions), ("anchor", c.anchors.map(\.id), [])] {
            XCTAssertEqual(Set(ids).subtracting(wired).subtracting(pending).sorted(), [], "\(what)s neither wired nor pending")
            XCTAssertEqual(pending.intersection(wired).sorted(), [], "\(what)s wired now: take them off the pending list")
            XCTAssertEqual(pending.subtracting(ids).sorted(), [], "pending \(what)s the catalog does not have")
        }
    }

    /// The seams isolation rests on: nothing in the app opens, reveals or asks for a file except through `External`.
    func testNothingLeavesTheAppAroundExternal() throws {
        for (name, text) in try files() where name != "DemoExternal.swift" {
            for call in ["NSWorkspace.shared.open(", "activateFileViewerSelecting(", "NSSavePanel()", "ShareLink("] {
                let used = text.components(separatedBy: "\n").contains { !$0.trimmingCharacters(in: .whitespaces).hasPrefix("//") && $0.contains(call) && !$0.contains("Posting" + call) }
                XCTAssertFalse(used, "\(name) calls \(call) directly; use External")
            }
        }
    }

    /// A demo is filmed for the public, and a path has the owner's name in it.
    func testNoPathIsShownAsItIs() throws {
        let shows = #"(?:Text\(|Label\(|\.help\(|TextField\(|message: |\\\()[^\n]*(?:\.path\b(?!\s*[:=)]?\s*\{)|stateDir|absoluteString)|Text\((?:verbatim: )?\w*[pP]ath\b"#
        let quiet = ["DemoMode.shown(", "ofItemAtPath", "atPath:", "lastPathComponent"]
        for (name, text) in try files() where !name.hasPrefix("Demo") {
            for line in text.components(separatedBy: "\n") where line.range(of: shows, options: .regularExpression) != nil {
                // The link of a posting is a web address.
                guard !quiet.contains(where: line.contains), !line.contains(".help(url.absoluteString)") else { continue }
                XCTFail("\(name) may show a path: \(line.trimmingCharacters(in: .whitespaces)); pass it through DemoMode.shown")
            }
        }
    }

    func testTheScanSeesWhatItShould() throws {
        XCTAssertEqual(Self.presentations("x\n  .sheet(isPresented: $a) {\n// .alert(\nPicker(\"A\", selection: $b) {\nmyPicker()").count, 2)
    }
}
#endif
