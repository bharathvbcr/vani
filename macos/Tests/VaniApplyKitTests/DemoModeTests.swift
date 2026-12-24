import Darwin
import XCTest
@testable import VaniApplyKit

final class DemoModeTests: XCTestCase {
    /// A valid demo root; `/tmp` keeps the socket path short, resolved because it is a link.
    static func makeRoot(_ t: XCTestCase) throws -> URL {
        let dir = URL(fileURLWithPath: "/private/tmp/vani-demo-\(UUID().uuidString.prefix(8))", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
        t.addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        try Data(#"{"version":1}"#.utf8).write(to: dir.appendingPathComponent(".vani-demo"))
        return dir
    }

    private func refusal(_ path: String, file: StaticString = #filePath, line: UInt = #line) -> String {
        guard case let .failure(why) = DemoRoot.validate(path: path) else { XCTFail("\(path) was accepted", file: file, line: line); return "" }
        return why.description
    }

    func testOnlyTheDemoBundleWithAValidRootIsActive() throws {
        let root = try Self.makeRoot(self)
        let args = ["app", DemoMode.argument, root.path]
        guard case let .active(r) = DemoMode.resolve(bundleID: DemoMode.bundleID, arguments: args) else { return XCTFail("not active") }
        XCTAssertEqual(r.url.path, root.path)
        // The shipped app, a look-alike and a bundle-less binary all ignore the argument, valid root or not.
        for id in ["dev.vbcr.vani.apply", "dev.vbcr.vani.apply.demo2", "DEV.VBCR.VANI.APPLY.DEMO", "", nil] {
            XCTAssertEqual(DemoMode.resolve(bundleID: id, arguments: args), .off, id ?? "nil")
            XCTAssertEqual(DemoMode.resolve(bundleID: id, arguments: ["app", DemoMode.argument, "/nope"]), .off)
        }
    }

    func testTheDemoBundleNeverFallsBackToNormal() throws {
        let root = try Self.makeRoot(self)
        for args in [["app"], ["app", DemoMode.argument], ["app", DemoMode.argument, ""], ["app", DemoMode.argument, "/nope"],
                     ["app", DemoMode.argument, root.path, DemoMode.argument, root.path], []] {
            guard case .refused = DemoMode.resolve(bundleID: DemoMode.bundleID, arguments: args) else { XCTFail("\(args)"); continue }
        }
    }

    func testThisProcessIsNotADemo() {
        XCTAssertEqual(DemoMode.current, .off)
        XCTAssertNil(DemoMode.root)
    }

    func testRootRefusals() throws {
        let root = try Self.makeRoot(self), fm = FileManager.default
        XCTAssertTrue(refusal("relative/path").contains("absolute"))
        XCTAssertTrue(refusal("/").contains("plain path"))
        XCTAssertTrue(refusal(root.path + "/../" + root.lastPathComponent).contains("plain path"))
        XCTAssertTrue(refusal(root.path + "-missing").contains("No such file"))
        let link = URL(fileURLWithPath: root.path + "-link")
        try fm.createSymbolicLink(at: link, withDestinationURL: root)
        defer { try? fm.removeItem(at: link) }
        XCTAssertTrue(refusal(link.path).contains("not a real directory"))
        for mode in [0o755, 0o770, 0o500, 0o1700] {
            XCTAssertEqual(chmod(root.path, mode_t(mode)), 0)
            XCTAssertTrue(refusal(root.path).contains("0700"), String(mode, radix: 8))
        }
        XCTAssertEqual(chmod(root.path, 0o700), 0)
        guard case let .failure(why) = DemoRoot.validate(path: root.path, uid: getuid() + 1) else { return XCTFail("another user's root") }
        XCTAssertTrue(why.description.contains("not owned"))
    }

    func testMarkerRefusals() throws {
        let root = try Self.makeRoot(self), marker = root.appendingPathComponent(".vani-demo")
        for bad in ["", "{}", "[]", "nope", #"{"version":2}"#, #"{"version":"1"}"#, String(repeating: " ", count: 2000) + #"{"version":1}"#] {
            try Data(bad.utf8).write(to: marker)
            XCTAssertTrue(refusal(root.path).contains("version"), String(bad.prefix(20)))
        }
        try FileManager.default.removeItem(at: marker)
        XCTAssertTrue(refusal(root.path).contains("missing"))
        let real = root.appendingPathComponent("real")
        try Data(#"{"version":1}"#.utf8).write(to: real)
        try FileManager.default.createSymbolicLink(at: marker, withDestinationURL: real)
        XCTAssertTrue(refusal(root.path).contains("link"))
        try FileManager.default.removeItem(at: marker)
        try FileManager.default.createDirectory(at: marker, withIntermediateDirectories: false)
        XCTAssertTrue(refusal(root.path).contains("regular file"))
        try FileManager.default.removeItem(at: marker)
        // Opening a pipe nobody writes to must not hang the launch.
        XCTAssertEqual(mkfifo(marker.path, 0o600), 0)
        XCTAssertTrue(refusal(root.path).contains("regular file"))
    }

    func testTheSocketPathLimit() throws {
        let base = try Self.makeRoot(self)
        func nested(_ length: Int) throws -> String {
            let name = String(repeating: "d", count: length - base.path.utf8.count - 1)
            let dir = base.appendingPathComponent(name)
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false, attributes: [.posixPermissions: 0o700])
            try Data(#"{"version":1}"#.utf8).write(to: dir.appendingPathComponent(".vani-demo"))
            return dir.path
        }
        // "/control.sock" is 13 bytes.
        guard case .success = DemoRoot.validate(path: try nested(90)) else { return XCTFail("103 bytes fit") }
        XCTAssertTrue(refusal(try nested(91)).contains("104 bytes"))
    }

    func testFileNames() throws {
        for ok in ["a", "take-1.mp4", "0_x", String(repeating: "a", count: 64)] { XCTAssertTrue(DemoRoot.isValidFileName(ok), ok) }
        for bad in ["", ".hidden", "-x", "_x", "A.png", "a/b", "..", "a b", "é", "a\n", String(repeating: "a", count: 65)] {
            XCTAssertFalse(DemoRoot.isValidFileName(bad), bad)
        }
        let root = DemoRoot(url: try Self.makeRoot(self))
        XCTAssertThrowsError(try root.outFile("../x"))
        XCTAssertEqual(try root.outFile("a.png").path, root.out.path + "/a.png")
        let first = try root.exportFile(suggested: "../Jobs Export 2026.XLSX")
        XCTAssertEqual(first.deletingLastPathComponent().path, root.out.path)
        XCTAssertEqual(first.lastPathComponent, "jobs-export-2026.xlsx")
        try Data().write(to: first)
        XCTAssertEqual(try root.exportFile(suggested: "../Jobs Export 2026.XLSX").lastPathComponent, "jobs-export-2026-2.xlsx")
        XCTAssertEqual(try root.exportFile(suggested: "").lastPathComponent, "export")
    }

    func testOutIsNeverALink() throws {
        let root = DemoRoot(url: try Self.makeRoot(self))
        try FileManager.default.createSymbolicLink(at: root.out, withDestinationURL: FileManager.default.temporaryDirectory)
        XCTAssertThrowsError(try root.outFile("a.png"))
    }

    // MARK: isolation

    func testADemoChildSeesOnlyTheRoot() throws {
        let root = DemoRoot(url: try Self.makeRoot(self))
        let env = VaniProcess.environment(configPath: "/owner/config.json", stateDir: "/owner/state", demo: root)
        XCTAssertEqual(env["HOME"], root.home.path)
        XCTAssertEqual(env["VANI_CONFIG"], root.config.path)
        XCTAssertEqual(env["VANI_STATE_DIR"], root.state.path)
        XCTAssertEqual(env["VANI_NO_KEYCHAIN"], "1")
        XCTAssertFalse(env.values.contains { $0.contains("/owner") || ($0.hasPrefix(NSHomeDirectory()) && !$0.hasPrefix(root.url.path)) })
        XCTAssertEqual(ChromeConnector.forCurrentUser(hostBinary: root.vani, demo: root).applicationSupport.path, root.home.path + "/Library/Application Support")
        XCTAssertEqual(JarvisLocation.load(from: root.store, environment: ["VANI_JARVIS_BINARY": "/x", "VANI_JARVIS_ROOT": "/y"], demo: root), .absent)
    }

    func testADemosTemporaryFilesAreItsOwn() throws {
        let root = DemoRoot(url: try Self.makeRoot(self)), pdf = Data("%PDF-1.4\n%%EOF".utf8)
        XCTAssertEqual(VaniProcess.environment(configPath: nil, stateDir: nil, demo: root)["TMPDIR"], root.url.path + "/home/tmp/")
        for _ in 0..<(ResumeStore.maxPreviewCopies + 2) {
            let copy = try ResumeStore.previewCopy(name: "Resume.pdf", data: pdf, demo: root)
            XCTAssertTrue(copy.path.hasPrefix(root.temp.path + "/"), "a demo preview prunes the owner's: \(copy.path)")
        }
    }

    func testNoPathShowsWhoseItIs() throws {
        let home = "/Users/someone"
        for (path, texts) in [("/Users/someone/Vani Demo", ["/Users/someone/Vani Demo"]), ("/private/tmp/r", ["/private/tmp/r", "/tmp/r"]), ("/tmp/r", ["/private/tmp/r", "/tmp/r"])] {
            let root = DemoRoot(url: URL(fileURLWithPath: path, isDirectory: true))
            for t in texts {
                XCTAssertEqual(DemoMode.shown("open \(t)/state/a.json: no; see \(t) and \(home)/x", demo: root, home: home),
                               "open ~/Vani Demo/state/a.json: no; see ~/Vani Demo and ~/x")
            }
            for t in ["", "nothing here", "/private/tm", "~/Vani Demo"] { XCTAssertEqual(DemoMode.shown(t, demo: root, home: home), t) }
        }
        XCTAssertEqual(DemoMode.shown("/Users/someone/x", demo: nil, home: home), "/Users/someone/x", "the owner's app shows paths as they are")
    }

    func testADemoStartsFromCleanSettingsAndTheOwnersAreLeft() throws {
        let domain = "vani-demo-defaults-\(UUID().uuidString)", defaults = try XCTUnwrap(UserDefaults(suiteName: domain))
        defer { defaults.removePersistentDomain(forName: domain) }
        defaults.set(true, forKey: "jobs.hide_duplicates")
        DemoMode.startFresh(demo: nil, defaults: defaults, domain: domain)
        XCTAssertTrue(defaults.bool(forKey: "jobs.hide_duplicates"))
        DemoMode.startFresh(demo: DemoRoot(url: try Self.makeRoot(self)), defaults: defaults, domain: domain)
        XCTAssertNil(defaults.object(forKey: "jobs.hide_duplicates"))
    }

    func testOutsideADemoTheSeamsAnswerAsShipped() {
        let env = VaniProcess.environment(configPath: "/c.json", stateDir: "/s", channel: .direct)
        XCTAssertEqual(env["HOME"], NSHomeDirectory())
        XCTAssertEqual(env["VANI_CONFIG"], "/c.json")
        XCTAssertEqual(env["VANI_STATE_DIR"], "/s")
        XCTAssertNil(env["VANI_NO_KEYCHAIN"])
        XCTAssertEqual(VaniProcess.defaultConfigPath(for: .direct), NSHomeDirectory() + "/Library/Application Support/Vani/config.json")
        XCTAssertEqual(VaniProcess.defaultStateDir(for: .direct), NSHomeDirectory() + "/Library/Application Support/Vani/state")
        XCTAssertEqual(AnthropicAccount.candidates.map(\.path), [NSHomeDirectory() + "/.local/bin/anthropic-account", "/opt/homebrew/bin/anthropic-account"])
        XCTAssertEqual(ChromeConnector.forCurrentUser(hostBinary: URL(fileURLWithPath: "/h")).applicationSupport.path,
                       FileManager.default.homeDirectoryForCurrentUser.path + "/Library/Application Support")
    }
}
