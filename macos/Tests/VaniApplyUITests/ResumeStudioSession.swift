import AppKit
import ApplicationServices
import XCTest

/// The driver side for Resume Studio AX tests: launches `ResumeStudioHost` as a second
/// process over a `ResumeStudioFixture`, inspects its live macOS accessibility tree, and
/// drives controls via `AXPress`. Skips cleanly when macOS 15 or Accessibility trust is unavailable.
final class ResumeStudioSession {
    struct State: Decodable, Equatable {
        var loaded: Bool
        var shownVersion: Int?
        var canEdit: Bool
        var isDirty: Bool
        var isRedraftOpen: Bool
        var rightPane: String
        var sections: [String]
        var entries: [String: [String]]
        var error: String?
    }

    struct Failure: Error, CustomStringConvertible {
        var description: String
    }

    static let launchTimeout: TimeInterval = 30
    static let waitTimeout: TimeInterval = 10
    static let maxNodes = 4000

    let fixture: ResumeStudioFixture
    private let process: Process
    private let input: FileHandle
    private let lines: LineReader
    private let app: AXUIElement

    /// Starts the Resume Studio host, or skips when this runner may not use the
    /// accessibility API (a skip, never a pass).
    init(fixture: ResumeStudioFixture, requireAccessibility: Bool = true) throws {
        guard #available(macOS 15, *) else {
            throw XCTSkip("the host needs macOS 15 for allowsWindowActivationEvents")
        }
        guard !requireAccessibility || AXIsProcessTrusted() else {
            throw XCTSkip("the test runner is not trusted for accessibility (System Settings › Privacy & Security › Accessibility), so Resume Studio controls cannot be driven")
        }
        self.fixture = fixture
        let p = Process()
        p.executableURL = URL(fileURLWithPath: ProcessInfo.processInfo.arguments[0])
        p.arguments = ["-XCTest", "VaniApplyUITests.ResumeStudioHost/testServe", Bundle(for: ResumeStudioHost.self).bundlePath]
        var env = ProcessInfo.processInfo.environment
        env[ResumeStudioHost.fixtureKey] = fixture.dir.path
        p.environment = env
        let inPipe = Pipe(), outPipe = Pipe()
        p.standardInput = inPipe
        p.standardOutput = outPipe
        try p.run()
        process = p
        input = inPipe.fileHandleForWriting
        lines = LineReader(outPipe.fileHandleForReading)
        app = AXUIElementCreateApplication(p.processIdentifier)
        AXUIElementSetMessagingTimeout(app, 5)
        guard lines.next(prefix: "READY", timeout: Self.launchTimeout) != nil else {
            close()
            throw Failure(description: "the Resume Studio host did not start within \(Int(Self.launchTimeout)) s")
        }
    }

    func close() {
        try? input.close()
        let deadline = Date().addingTimeInterval(5)
        while process.isRunning, Date() < deadline { Thread.sleep(forTimeInterval: 0.05) }
        if process.isRunning { process.terminate() }
    }

    // MARK: Model commands

    func state() throws -> State {
        send("state")
        guard let line = lines.next(prefix: "STATE ", timeout: Self.waitTimeout) else {
            throw Failure(description: "the Resume Studio host did not report its state")
        }
        return try JSONDecoder().decode(State.self, from: Data(line.dropFirst("STATE ".count).utf8))
    }

    @discardableResult
    func waitForState(_ what: String, timeout: TimeInterval = waitTimeout, _ ok: (State) -> Bool) throws -> State {
        let deadline = Date().addingTimeInterval(timeout)
        var last = try state()
        while !ok(last) {
            guard Date() < deadline else {
                throw Failure(description: "Resume Studio never reached \(what) within \(Int(timeout)) s; last state: \(last)")
            }
            Thread.sleep(forTimeInterval: 0.1)
            last = try state()
        }
        return last
    }

    func openRedraft() throws {
        send("openRedraft")
        guard lines.next(prefix: "OK", timeout: Self.waitTimeout) != nil else {
            throw Failure(description: "the Resume Studio host did not confirm openRedraft")
        }
    }

    func closeRedraft() throws {
        send("closeRedraft")
        guard lines.next(prefix: "OK", timeout: Self.waitTimeout) != nil else {
            throw Failure(description: "the Resume Studio host did not confirm closeRedraft")
        }
    }

    func addEntry(_ entryID: String, to section: String) throws {
        send("addEntry \(entryID) \(section)")
        guard lines.next(prefix: "OK", timeout: Self.waitTimeout) != nil else {
            throw Failure(description: "the Resume Studio host did not confirm addEntry")
        }
    }

    func setPane(_ pane: String) throws {
        send("pane \(pane)")
        guard lines.next(prefix: "OK", timeout: Self.waitTimeout) != nil else {
            throw Failure(description: "the Resume Studio host did not confirm pane \(pane)")
        }
    }

    // MARK: Accessibility

    func element(_ what: String, timeout: TimeInterval = waitTimeout, _ match: (AX) -> Bool) throws -> AX {
        let deadline = Date().addingTimeInterval(timeout)
        while true {
            if let found = AX(app).first(limit: Self.maxNodes, match) { return found }
            guard Date() < deadline else {
                throw Failure(description: "no \(what) appeared within \(Int(timeout)) s in:\n" + AX(app).dump(limit: 200))
            }
            Thread.sleep(forTimeInterval: 0.1)
        }
    }

    func elements(_ match: (AX) -> Bool) -> [AX] { AX(app).all(limit: Self.maxNodes, match) }

    /// Interactive buttons in the host window that expose neither an AXTitle nor an AXDescription,
    /// excluding standard macOS titlebar chrome buttons.
    func unlabeledButtons() -> [AX] {
        let chromeSubroles: Set<String> = [
            kAXCloseButtonSubrole,
            kAXMinimizeButtonSubrole,
            kAXZoomButtonSubrole,
            kAXFullScreenButtonSubrole,
        ]
        return elements { el in
            el.role == kAXButtonRole
                && !chromeSubroles.contains(el.subrole)
                && el.accessibleName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
    }

    /// Text inputs in the host window that expose no accessible name (AXTitle / AXDescription),
    /// regardless of whether a placeholder is set.
    func unlabeledTextInputs() -> [AX] {
        elements { el in
            (el.role == kAXTextFieldRole || el.role == kAXTextAreaRole)
                && el.accessibleName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
    }

    func press(_ el: AX, _ what: String) throws {
        let err = AXUIElementPerformAction(el.ref, kAXPressAction as CFString)
        guard err == .success else { throw Failure(description: "AXPress on \(what) failed: \(err.rawValue)") }
    }

    private func send(_ line: String) {
        _ = fcntl(input.fileDescriptor, F_SETNOSIGPIPE, 1)
        try? input.write(contentsOf: Data((line + "\n").utf8))
    }
}
