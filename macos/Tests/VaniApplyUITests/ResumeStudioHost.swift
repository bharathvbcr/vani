import AppKit
import SwiftUI
import XCTest
@testable import VaniApply
import VaniApplyKit

/// The host side of the Resume Studio AX tests: this test bundle, re-run by
/// `ResumeStudioSession` as a second process, shows `ResumeStudioContent` in an
/// invisible window over the fake `vani` in the fixture folder.
///
/// On stdin it accepts:
/// - `state` -> `STATE <json>` with the editor's loaded status, version, redraft sheet state, sections, and entries
/// - `openRedraft` -> opens the Redraft sheet and replies `OK`
/// - `closeRedraft` -> closes the Redraft sheet and replies `OK`
/// - `addEntry <entryID> <sectionTitle>` -> adds a pool entry to the section and replies `OK`
/// - `pane <Page|Coverage|Versions>` -> switches the right pane and replies `OK`
final class ResumeStudioHost: XCTestCase {
    static let fixtureKey = "VANI_STUDIO_UI_HOST"

    @MainActor
    func testServe() throws {
        guard let dir = ProcessInfo.processInfo.environment[Self.fixtureKey] else {
            throw XCTSkip("runs only as the Resume Studio UI tests' host process")
        }
        setvbuf(stdout, nil, _IONBF, 0)
        let host = StudioHostController(dir: URL(fileURLWithPath: dir))
        host.start()
        FileHandle.standardInput.readabilityHandler = { h in
            let data = h.availableData
            Task { @MainActor in host.feed(data) }
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + StudioHostController.maxLifetime) {
            FileHandle.standardError.write(Data("studio host: lived past \(Int(StudioHostController.maxLifetime)) s, exiting\n".utf8))
            exit(3)
        }
        NSApplication.shared.run()
    }
}

@MainActor
private final class StudioHostController {
    static let maxLifetime: TimeInterval = 180
    static let maxLine = 4096

    let jobs: JobsModel
    let editor: ResumeStudioEditor
    let closer = WindowCloser()
    let window: NSWindow
    private var buffer = Data()

    init(dir: URL) {
        let vani = dir.appendingPathComponent("vani")
        let runner = DraftRunner(vaniBinary: vani, key: { nil }, decisionKey: { nil })
        let store = BankStore(directory: dir.appendingPathComponent("bank", isDirectory: true))
        let stateDir = dir.appendingPathComponent("state").path
        let config = dir.appendingPathComponent("config.json").path
        jobs = JobsModel(
            client: { JobsClient(vaniBinary: vani, configPath: config, stateDir: stateDir, timeout: 10) },
            resume: { ResumeStudioClient(runner: runner) },
            bankStore: { store }
        )
        let job = try? JSONDecoder().decode(Job.self, from: Data(ResumeStudioFixture.jobJSON.utf8))
        jobs.resume.candidate = { _ in job }
        editor = ResumeStudioEditor(key: ResumeStudioFixture.key, resume: jobs.resume, job: job)
        window = NSWindow(
            contentRect: NSRect(x: 40, y: 40, width: 1200, height: 820),
            styleMask: [.titled, .resizable, .closable, .miniaturizable],
            backing: .buffered,
            defer: false
        )
    }

    func start() {
        let app = NSApplication.shared
        app.setActivationPolicy(.accessory)
        guard #available(macOS 15, *) else { exit(4) }
        let view = NSHostingView(
            rootView: ResumeStudioContent(editor: editor, closer: closer)
                .environment(jobs)
                .allowsWindowActivationEvents(true)
        )
        window.isReleasedWhenClosed = false
        window.contentView = view
        window.setContentSize(NSSize(width: 1200, height: 820))
        Self.makeInvisible(window)
        window.orderFrontRegardless()
        Task { await editor.open() }
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { print("READY \(getpid())") }
    }

    func feed(_ data: Data) {
        if data.isEmpty { exit(0) }
        buffer.append(data)
        while let nl = buffer.firstIndex(of: 0x0A) {
            let line = String(decoding: buffer[..<nl], as: UTF8.self)
            buffer.removeSubrange(...nl)
            handle(line)
        }
        if buffer.count > Self.maxLine { buffer.removeAll() }
    }

    private func handle(_ line: String) {
        let parts = line.split(separator: " ", maxSplits: 2).map(String.init)
        switch parts.first {
        case "state":
            print("STATE " + stateJSON())
        case "openRedraft":
            editor.openRedraft()
            print("OK")
        case "closeRedraft":
            editor.closeRedraft()
            print("OK")
        case "addEntry":
            guard parts.count == 3 else {
                print("ERROR bad addEntry: \(line.prefix(80))")
                return
            }
            editor.addEntry(parts[1], to: parts[2])
            print("OK")
        case "pane":
            guard parts.count == 2, let pane = ResumeStudioEditor.RightPane(rawValue: parts[1]) else {
                print("ERROR bad pane: \(line.prefix(80))")
                return
            }
            editor.rightPane = pane
            print("OK")
        default:
            print("ERROR unknown command: \(line.prefix(80))")
        }
    }

    private static func makeInvisible(_ w: NSWindow) {
        if ProcessInfo.processInfo.environment["VANI_UI_HOST_VISIBLE"] == "1" { return }
        w.alphaValue = 0
        w.hasShadow = false
        w.isOpaque = false
        w.backgroundColor = .clear
        w.collectionBehavior = [.stationary, .ignoresCycle, .transient, .fullScreenAuxiliary]
        w.isExcludedFromWindowsMenu = true
    }

    private func stateJSON() -> String {
        var entries: [String: [String]] = [:]
        for section in editor.draft?.sections ?? [] where section.kind == .entries {
            entries[section.title] = section.entries.map(\.id)
        }
        let s: [String: Any] = [
            "loaded": editor.loading == .loaded,
            "shownVersion": editor.shownVersion ?? NSNull(),
            "canEdit": editor.canEdit,
            "isDirty": editor.isDirty,
            "isRedraftOpen": editor.isRedraftOpen,
            "rightPane": editor.rightPane.rawValue,
            "sections": editor.draft?.sections.map(\.title) ?? [],
            "entries": entries,
            "error": editor.failure?.message ?? NSNull(),
        ]
        let data = (try? JSONSerialization.data(withJSONObject: s, options: [.sortedKeys])) ?? Data("{}".utf8)
        return String(decoding: data, as: UTF8.self)
    }
}
