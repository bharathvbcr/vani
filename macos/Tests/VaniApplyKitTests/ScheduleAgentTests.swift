import Foundation
import XCTest
@testable import VaniApplyKit

private let sentinel = "sk-or-v1-SENTINEL-must-reach-only-the-childs-environment"

/// The schedule agent: the daemon's launch (environment, key outcomes), its relaunch policy
/// and supervision (real child processes), its log, and the plist and bundle script that ship
/// it. Nothing registers anything with launchd and nothing reads the real Keychain.
final class ScheduleAgentTests: XCTestCase {

    private func settingsDir(config: String = "", state: String = "", account: String = "") throws -> URL {
        let dir = try tempDir(self)
        try DraftSettings(vaniConfig: config, vaniStateDir: state, anthropicAccount: account).save(to: dir)
        return dir
    }

    private let vani = URL(fileURLWithPath: "/opt/vani-under-test/vani")

    private func attempt(_ dir: URL, keys: DraftRunner.KeySource = .noKey, timeout: TimeInterval = 5,
                         key: @escaping KeyLookup) -> ScheduleAttempt {
        ScheduleAgent.attempt(settingsDir: dir, vaniBinary: vani, keys: keys, keychainTimeout: timeout, decisionKey: key)
    }

    private func launch(_ a: ScheduleAttempt, file: StaticString = #filePath, line: UInt = #line) throws -> (DraftRunner.Launch, URL, String) {
        guard case let .start(l, log, fp) = a else {
            XCTFail("expected a start, got \(a)", file: file, line: line)
            throw XCTSkip("no launch")
        }
        return (l, log, fp)
    }

    // MARK: the environment builder

    func testTheDaemonGetsTheSavedPairAndTheKeyInItsEnvironmentOnly() throws {
        let dir = try settingsDir(config: "/Users/o/cfg/config.json", state: "/Users/o/cfg/state")
        let (l, log, _) = try launch(attempt(dir) { sentinel })
        XCTAssertEqual(l.program, vani)
        XCTAssertEqual(l.arguments, ["daemon"])
        XCTAssertEqual(l.environment["VANI_CONFIG"], "/Users/o/cfg/config.json")
        XCTAssertEqual(l.environment["VANI_STATE_DIR"], "/Users/o/cfg/state")
        XCTAssertEqual(l.environment["OPENROUTER_API_KEY"], sentinel)
        XCTAssertEqual(l.decisionKey, .present)
        // The same minimal environment a manual run gets: nothing of this process's.
        XCTAssertEqual(Set(l.environment.keys), ["PATH", "HOME", "USER", "TMPDIR", "VANI_CONFIG", "VANI_STATE_DIR", "OPENROUTER_API_KEY", "VANI_NO_KEYCHAIN"])
        XCTAssertEqual(l.environment["VANI_NO_KEYCHAIN"], "1", "the app read the key; vani must not read the Keychain again")
        XCTAssertEqual(log.path, "/Users/o/cfg/state/logs/vani.err.log", "the log `vani launchd plist` also uses")
        // The same environment ManualRunLauncher builds, key included.
        let manual = DraftSettings(vaniConfig: "/Users/o/cfg/config.json", vaniStateDir: "/Users/o/cfg/state")
            .runner(vaniBinary: vani, keys: .noKey, decisionKey: { sentinel }, jarvis: .absent)
        guard case let .launch(m) = manual.prepare(["run-once"], withDecisionKey: true) else { return XCTFail("manual run refused") }
        XCTAssertEqual(m.environment, l.environment)
    }

    func testEmptySettingsPinTheDefaultPairNotNothing() throws {
        let (l, log, _) = try launch(attempt(try settingsDir()) { nil })
        XCTAssertEqual(l.environment["VANI_CONFIG"], VaniProcess.defaultConfigPath)
        XCTAssertEqual(l.environment["VANI_STATE_DIR"], VaniProcess.defaultStateDir)
        #if MAC_APP_STORE
        XCTAssertEqual(VaniProcess.defaultStateDir, AppGroup.vaniDirectory().appendingPathComponent("state", isDirectory: true).path, "App Group state dir in MAS build")
        #else
        XCTAssertEqual(VaniProcess.defaultStateDir, NSHomeDirectory() + "/Library/Application Support/Vani/state", "config.Paths on macOS")
        #endif
        XCTAssertEqual(log.path, VaniProcess.defaultStateDir + "/logs/vani.err.log")
    }

    func testAMissingKeyStartsTheDaemonWithoutItAndSaysNotFound() throws {
        for lookup in [{ nil }, { "" }, { "  \n" }] as [KeyLookup] {
            let (l, _, _) = try launch(attempt(try settingsDir(), key: lookup))
            XCTAssertNil(l.environment["OPENROUTER_API_KEY"])
            XCTAssertEqual(l.environment["VANI_NO_KEYCHAIN"], "1", "a missing key is not looked for again by vani")
            XCTAssertEqual(l.decisionKey, .notFound, "a missing key is a visible outcome, not a quiet no-op")
            XCTAssertTrue(ScheduleAgent.describe(l.decisionKey).contains("model disabled"))
        }
    }

    func testADeniedKeychainReadStartsTheDaemonWithoutTheKeyAndSaysWhy() throws {
        let (l, _, _) = try launch(attempt(try settingsDir()) { throw BankError("Keychain refused access to openrouter-api-key (status -25293)") })
        XCTAssertNil(l.environment["OPENROUTER_API_KEY"])
        XCTAssertEqual(l.environment["VANI_NO_KEYCHAIN"], "1", "a refused or unanswered read is not retried by vani behind the app")
        guard case let .failed(why) = l.decisionKey else { return XCTFail("outcome \(l.decisionKey)") }
        XCTAssertTrue(why.contains("-25293"))
        XCTAssertTrue(ScheduleAgent.describe(l.decisionKey).contains("model disabled"))
    }

    func testAKeychainPromptNobodyAnswersIsBoundedAndTheDaemonStartsWithoutTheKey() throws {
        let started = Date()
        let (l, _, _) = try launch(attempt(try settingsDir(), timeout: 0.3) {
            Thread.sleep(forTimeInterval: 30)
            return sentinel
        })
        XCTAssertLessThan(Date().timeIntervalSince(started), 3, "the read is abandoned at its bound, not waited out")
        XCTAssertNil(l.environment["OPENROUTER_API_KEY"])
        XCTAssertEqual(l.environment["VANI_NO_KEYCHAIN"], "1", "a refused or unanswered read is not retried by vani behind the app")
        guard case let .failed(why) = l.decisionKey else { return XCTFail("outcome \(l.decisionKey)") }
        XCTAssertTrue(why.contains("not answered"))
    }

    func testTheKeyIsNeverInTheLogOrTheDescriptions() throws {
        let (l, _, _) = try launch(attempt(try settingsDir()) { sentinel })
        XCTAssertFalse(ScheduleAgent.describe(l.decisionKey).contains("SENTINEL"))
        XCTAssertFalse(ScheduleLog.line(ScheduleAgent.describe(l.decisionKey)).contains("SENTINEL"))
        // A denied read's reason names the service and status, never a value.
        for outcome in [DraftRunner.KeyOutcome.present, .notFound, .notRequested, .failed("x")] {
            XCTAssertFalse(ScheduleAgent.describe(outcome).contains("SENTINEL"))
        }
    }

    func testUnreadableOrRelativeSettingsRefuseInsteadOfStartingAgainstTheWrongPair() throws {
        let broken = try tempDir(self)
        try Data("{not json".utf8).write(to: broken.appendingPathComponent("draft-settings.json"))
        guard case let .cannotStart(why, _) = attempt(broken, key: { sentinel }) else { return XCTFail("started on unreadable settings") }
        XCTAssertTrue(why.contains("unreadable"), why)
        XCTAssertNil(ScheduleAgent.currentFingerprint(settingsDir: broken), "an edit in progress never restarts a running daemon")

        let relative = try tempDir(self)
        try Data(#"{"vaniConfig":"rel/config.json"}"#.utf8).write(to: relative.appendingPathComponent("draft-settings.json"))
        guard case let .cannotStart(why2, _) = attempt(relative, key: { sentinel }) else { return XCTFail("started on a relative path") }
        XCTAssertTrue(why2.contains("absolute"), why2)
    }

    func testAnAnthropicConfigWithoutTheLauncherRefusesRatherThanStartKeyless() throws {
        let fake = try fakeConfigModelsVani(self)
        let dir = try tempDir(self)
        let cfg = dir.appendingPathComponent("config.json")
        try Data(#"{"llm":{"provider":"anthropic"}}"#.utf8).write(to: cfg)
        let settings = try settingsDir(config: cfg.path, state: dir.appendingPathComponent("state").path)
        guard case let .cannotStart(why, log) = ScheduleAgent.attempt(settingsDir: settings, vaniBinary: fake, keys: .anthropicAccount(nil), keychainTimeout: 5, decisionKey: { nil }) else {
            return XCTFail("started an anthropic config with no anthropic-account")
        }
        XCTAssertTrue(why.contains("anthropic-account is not installed"), why)
        XCTAssertNotNil(log, "the refusal is written to the daemon log")
    }

    /// Switching the decision or llm provider in Settings rewrites the config, not the settings;
    /// the daemon must still restart, because it holds the old provider's key.
    func testTheFingerprintTracksTheProvidersKeys() throws {
        let fake = try fakeConfigModelsVani(self)
        let cfgDir = try tempDir(self)
        let cfg = cfgDir.appendingPathComponent("config.json")
        let dir = try settingsDir(config: cfg.path, state: cfgDir.appendingPathComponent("state").path)
        func fp(_ json: String) throws -> String {
            try Data(json.utf8).write(to: cfg)
            return try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir, vaniBinary: fake))
        }
        let liquid = try fp(#"{"decide":{"openrouter_model":"liquid/d1.2-ultra"},"llm":{"provider":"anthropic"}}"#)
        let subq = try fp(#"{"decide":{"provider":"subq"},"llm":{"provider":"anthropic"}}"#)
        let gemini = try fp(#"{"decide":{"provider":"subq"},"llm":{"provider":"gemini"}}"#)
        XCTAssertEqual(Set([liquid, subq, gemini]).count, 3, "each switch restarts the daemon")
        XCTAssertEqual(liquid, try fp(#"{"decide":{"openrouter_model":"other"},"llm":{"provider":"anthropic"},"watchlist":[]}"#),
                       "an edit that changes no key does not restart it")
    }

    func testTheFingerprintTracksThePairAndTheAccount() throws {
        let a = try settingsDir(config: "/a/config.json", state: "/a/state")
        let b = try settingsDir(config: "/b/config.json", state: "/a/state")
        let c = try settingsDir(config: "/a/config.json", state: "/a/state", account: "work")
        let fa = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: a))
        XCTAssertNotEqual(fa, ScheduleAgent.currentFingerprint(settingsDir: b))
        XCTAssertNotEqual(fa, ScheduleAgent.currentFingerprint(settingsDir: c))
        XCTAssertEqual(fa, ScheduleAgent.currentFingerprint(settingsDir: try settingsDir(config: "/a/config.json", state: "/a/state")))
    }

    private func makeFakeJarvisFixture(name: String = "jarvis") throws -> (binary: URL, root: URL, bank: URL) {
        let dir = try tempDir(self)
        let bin = dir.appendingPathComponent(name)
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: bin)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: bin.path)
        let root = dir.appendingPathComponent("root")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        let bank = dir.appendingPathComponent("bank.json")
        try Data("{}".utf8).write(to: bank)
        return (bin, root, bank)
    }

    private func writeJarvisJSON(in dir: URL, binary: String, root: String, bank: String = "") throws {
        var obj: [String: String] = ["binary": binary, "root": root]
        if !bank.isEmpty { obj["bank"] = bank }
        let data = try JSONSerialization.data(withJSONObject: obj)
        try data.write(to: dir.appendingPathComponent(JarvisLocation.fileName))
    }

    func testAttemptPropagatesJarvisEnvWhenConfigured() throws {
        let dir = try settingsDir(config: "/Users/o/cfg/config.json", state: "/Users/o/cfg/state")
        let fx = try makeFakeJarvisFixture()
        try writeJarvisJSON(in: dir, binary: fx.binary.path, root: fx.root.path, bank: fx.bank.path)

        let (l, _, _) = try launch(attempt(dir) { sentinel })
        XCTAssertEqual(l.environment["VANI_JARVIS_BINARY"], fx.binary.path)
        XCTAssertEqual(l.environment["VANI_JARVIS_ROOT"], fx.root.path)
        XCTAssertEqual(l.environment["VANI_JARVIS_BANK"], fx.bank.path)
    }

    func testAttemptRefusesBrokenJarvisWithoutLeakingContents() throws {
        let dir = try settingsDir(config: "/Users/o/cfg/config.json", state: "/Users/o/cfg/state")
        let secret = "SECRET-JARVIS-BODY-TOKEN"
        try Data("{not valid json \(secret)".utf8).write(to: dir.appendingPathComponent(JarvisLocation.fileName))
        guard case let .cannotStart(why, log) = attempt(dir, key: { sentinel }) else {
            return XCTFail("expected cannotStart for malformed jarvis.json")
        }
        XCTAssertNotNil(log)
        XCTAssertTrue(why.contains("Jarvis"), why)
        XCTAssertFalse(why.contains(secret), "refusal must never include raw jarvis.json contents")

        // contacts-copied without jarvis.json is also broken and must fail closed.
        let markerOnly = try settingsDir(config: "/Users/o/cfg/config.json", state: "/Users/o/cfg/state")
        ContactsMarker.write(in: markerOnly)
        guard case let .cannotStart(why2, log2) = attempt(markerOnly, key: { sentinel }) else {
            return XCTFail("expected cannotStart when contacts-copied exists without jarvis.json")
        }
        XCTAssertNotNil(log2)
        XCTAssertTrue(why2.contains("Jarvis"), why2)
    }

    func testFingerprintTracksJarvisJSONAndContactsCopiedMarker() throws {
        let dir = try settingsDir(config: "/Users/o/cfg/config.json", state: "/Users/o/cfg/state")
        let fx1 = try makeFakeJarvisFixture(name: "jarvis1")
        let fx2 = try makeFakeJarvisFixture(name: "jarvis2")
        let jarvisFile = dir.appendingPathComponent(JarvisLocation.fileName)
        let markerFile = dir.appendingPathComponent(ContactsMarker.name)

        let fpAbsent = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))

        // Adding jarvis.json changes the fingerprint.
        try writeJarvisJSON(in: dir, binary: fx1.binary.path, root: fx1.root.path, bank: fx1.bank.path)
        let fpConfigured1 = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))
        XCTAssertNotEqual(fpAbsent, fpConfigured1)

        // Adding contacts-copied beside valid jarvis.json changes the fingerprint.
        ContactsMarker.write(in: dir)
        let fpConfiguredWithMarker = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))
        XCTAssertNotEqual(fpConfigured1, fpConfiguredWithMarker)

        // Editing jarvis.json changes the fingerprint.
        try writeJarvisJSON(in: dir, binary: fx2.binary.path, root: fx2.root.path, bank: fx2.bank.path)
        let fpConfigured2 = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))
        XCTAssertNotEqual(fpConfiguredWithMarker, fpConfigured2)

        // Breaking jarvis.json changes the fingerprint.
        try Data("{broken".utf8).write(to: jarvisFile)
        let fpBroken = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))
        XCTAssertNotEqual(fpConfigured2, fpBroken)

        // Removing jarvis.json while contacts-copied remains still changes the fingerprint (different broken reason).
        try FileManager.default.removeItem(at: jarvisFile)
        let fpMarkerOnly = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))
        XCTAssertNotEqual(fpBroken, fpMarkerOnly)
        XCTAssertNotEqual(fpAbsent, fpMarkerOnly)

        // Removing contacts-copied returns to the absent fingerprint.
        try FileManager.default.removeItem(at: markerFile)
        let fpRemovedAll = try XCTUnwrap(ScheduleAgent.currentFingerprint(settingsDir: dir))
        XCTAssertEqual(fpRemovedAll, fpAbsent)
    }

    // MARK: relaunch policy

    func testRelaunchWaitDoublesToACapAndNeverSpins() {
        var p = RelaunchPolicy(base: 10, cap: 300, stableAfter: 300)
        XCTAssertEqual((0..<9).map { _ in p.exited(after: 1) }, [10, 20, 40, 80, 160, 300, 300, 300, 300])
        // A crash loop for a day is a bounded number of starts, not a tight loop.
        var loop = RelaunchPolicy()
        var waited = 0.0, starts = 0
        while waited < 86_400 { waited += loop.exited(after: 0); starts += 1 }
        XCTAssertLessThan(starts, 400)
        // Never zero and never past the cap, whatever the history.
        for _ in 0..<10_000 { let w = loop.exited(after: 0); XCTAssertTrue(w >= 10 && w <= 300) }
    }

    func testALongLivedDaemonStartsTheBackoffOver() {
        var p = RelaunchPolicy(base: 10, cap: 300, stableAfter: 300)
        for _ in 0..<8 { _ = p.exited(after: 2) }
        XCTAssertEqual(p.exited(after: 600), 10, "it ran ten minutes: this is a fresh failure")
        XCTAssertEqual(p.exited(after: 2), 20)
        XCTAssertEqual(p.exited(after: 299), 40, "just under stable is still a short run")
    }

    // MARK: log

    func testLogLinesAreOneBoundedLineEach() {
        let line = ScheduleLog.line("a\nb\r\nc " + String(repeating: "x", count: 1000), at: Date(timeIntervalSince1970: 0))
        XCTAssertTrue(line.hasPrefix("1970-01-01T00:00:00Z vani-schedule-agent: a b c "))
        XCTAssertEqual(line.filter { $0 == "\n" }.count, 1)
        XCTAssertLessThan(line.count, 500)
    }

    func testLogAppendsRefusesSymlinksAndRotatesWhenLarge() throws {
        let dir = try tempDir(self)
        let log = dir.appendingPathComponent("logs/vani.err.log")
        let writer = ScheduleLog()
        writer.write("first", to: log)
        writer.write("second", to: log)
        let text = try String(contentsOf: log, encoding: .utf8)
        XCTAssertEqual(text.split(separator: "\n").count, 2)
        XCTAssertEqual(try FileManager.default.attributesOfItem(atPath: log.path)[.posixPermissions] as? Int, 0o600)

        ScheduleLog.rotateIfLarge(log, maxBytes: 5)
        XCTAssertFalse(FileManager.default.fileExists(atPath: log.path))
        XCTAssertEqual(try String(contentsOf: URL(fileURLWithPath: log.path + ".1"), encoding: .utf8), text)

        // A symlink planted at the log is not written through.
        let target = dir.appendingPathComponent("elsewhere")
        try Data("untouched".utf8).write(to: target)
        try FileManager.default.createSymbolicLink(at: log, withDestinationURL: target)
        writer.write("through the link", to: log)
        XCTAssertEqual(try String(contentsOf: target, encoding: .utf8), "untouched")
        ScheduleLog.rotateIfLarge(log, maxBytes: 1)
        XCTAssertNotNil(try? FileManager.default.destinationOfSymbolicLink(atPath: log.path), "a symlink is not rotated either")
    }

    func testAppendKeepsEarlierOutputAndTheDefaultStillTruncates() throws {
        let dir = try tempDir(self)
        let log = dir.appendingPathComponent("l.log")
        func run(_ say: String, append: Bool) throws {
            let done = expectation(description: say)
            _ = try VaniProcess.launch(URL(fileURLWithPath: "/bin/echo"), arguments: [say], environment: [:], log: log, append: append) { _ in done.fulfill() }
            wait(for: [done], timeout: 10)
        }
        try run("one", append: true)
        try run("two", append: true)
        XCTAssertEqual(try String(contentsOf: log, encoding: .utf8), "one\ntwo\n")
        try run("three", append: false)
        XCTAssertEqual(try String(contentsOf: log, encoding: .utf8), "three\n")
    }

    // MARK: supervisor (real children)

    private struct Rig {
        let dir: URL
        let log: URL
        func script(_ body: String) throws -> URL {
            let url = dir.appendingPathComponent("daemon-\(UUID().uuidString).sh")
            try Data("#!/bin/sh\n\(body)\n".utf8).write(to: url)
            try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
            return url
        }
        func start(_ program: URL, env: [String: String] = [:], key: DraftRunner.KeyOutcome = .present, fingerprint: String = "fp") -> ScheduleAttempt {
            .start(DraftRunner.Launch(program: program, arguments: ["daemon"], environment: env, decisionKey: key), log: log, fingerprint: fingerprint)
        }
        var logText: String { (try? String(contentsOf: log, encoding: .utf8)) ?? "" }
    }

    private func rig() throws -> Rig {
        let dir = try tempDir(self)
        return Rig(dir: dir, log: dir.appendingPathComponent("logs/vani.err.log"))
    }

    private func supervise(_ rig: Rig, attempt: @escaping @Sendable () -> ScheduleAttempt,
                           fingerprint: @escaping @Sendable () -> String? = { nil },
                           keyExists: (@Sendable () -> Bool?)? = nil,
                           keyMetadata: (@Sendable () -> Keychain.ItemMetadata?)? = nil,
                           policy: RelaunchPolicy = RelaunchPolicy(base: 0.05, cap: 0.1, stableAfter: 60),
                           watch: TimeInterval = 0.1, grace: TimeInterval = 5,
                           watchBound: TimeInterval = ScheduleAgentConstants.watchBound) -> (ScheduleSupervisor, DispatchSemaphore) {
        let s = ScheduleSupervisor(attempt: attempt, currentFingerprint: fingerprint, keyExists: keyExists, keyMetadata: keyMetadata, policy: policy,
                                   fallbackLog: rig.log, watchInterval: watch, stopGrace: grace, watchBound: watchBound)
        let done = DispatchSemaphore(value: 0)
        let ended = Box("running")
        Thread { s.run(); ended.set("ended"); done.signal() }.start()
        // A test that throws or fails an XCTUnwrap before its own stop() would leave its daemon
        // script alive. Teardown stops this supervisor and SIGKILLs the child it launched (its own
        // job, by the pid the supervisor holds; nothing is matched by name) until run() returns.
        addTeardownBlock {
            s.stop()
            _ = pollUntil(8) { s.forceStopChild(); return ended.get() == "ended" }
        }
        return (s, done)
    }

    /// One positive integer in canonical decimal (no sign, no leading zero), with at most one
    /// trailing newline. A partial, padded, overlong, or non-ASCII digit string is not a published pid:
    /// `Int32` would otherwise turn a 20-digit string of zeros plus one into pid 1.
    private func isPublishedPid(_ raw: String) -> Bool {
        let body = raw.hasSuffix("\n") ? raw.dropLast() : Substring(raw)
        guard !body.isEmpty, !body.contains("\n"), body.allSatisfy({ $0 >= "0" && $0 <= "9" }) else { return false }
        guard let pid = Int32(body), pid > 0 else { return false }
        return String(pid) == String(body)
    }

    private func waitUntil(_ timeout: TimeInterval = 10, _ condition: () -> Bool) -> Bool {
        pollUntil(timeout, condition)
    }

    func testADaemonThatKeepsCrashingIsStartedAgainWithABoundedWaitAndNeverGivenUpOn() throws {
        let r = try rig()
        // The second daemon the ledger lock refuses looks the same: it exits at once, non-zero.
        let program = try r.script("echo 'vani: ledger: locked by another process'; exit 3")
        let (s, done) = supervise(r, attempt: { r.start(program) })
        XCTAssertTrue(waitUntil { s.starts >= 4 }, "it kept starting it: \(r.logText)")
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertLessThan(s.starts, 40, "bounded by the wait, not a tight loop")
        XCTAssertTrue(r.logText.contains("daemon ended (status 3)"))
        XCTAssertTrue(r.logText.contains("starting it again in"))
        XCTAssertTrue(r.logText.contains("vani: ledger: locked"), "the daemon's own output is in the same log, appended not truncated")
    }

    func testAStartThatCannotBeBuiltIsRetriedAndLoggedNotSpun() throws {
        let r = try rig()
        let calls = Counter()
        let (s, done) = supervise(r, attempt: { calls.bump(); return .cannotStart("settings are unreadable", log: r.log) })
        XCTAssertTrue(waitUntil { calls.value >= 3 })
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertEqual(s.starts, 0)
        XCTAssertLessThan(calls.value, 40)
        XCTAssertTrue(r.logText.contains("cannot start the daemon: settings are unreadable"))
    }

    func testAMissingBinaryIsLoggedAndRetried() throws {
        let r = try rig()
        let (s, done) = supervise(r, attempt: { r.start(URL(fileURLWithPath: "/nonexistent/vani")) })
        XCTAssertTrue(waitUntil { r.logText.contains("trying again in") })
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertTrue(r.logText.contains("the vani binary is missing"))
    }

    func testTheKeyReachesTheChildAndNothingElseWritesIt() throws {
        let r = try rig()
        let marker = r.dir.appendingPathComponent("marker")
        let program = try r.script("printf '%s' \"$OPENROUTER_API_KEY\" > '\(marker.path)'; exec sleep 30")
        let (s, done) = supervise(r, attempt: { r.start(program, env: ["OPENROUTER_API_KEY": sentinel, "PATH": "/usr/bin:/bin"]) })
        XCTAssertTrue(waitUntil { (try? String(contentsOf: marker, encoding: .utf8)) == sentinel }, "the child holds the key")
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertFalse(r.logText.contains("SENTINEL"), "the agent's own log lines never hold it")
        XCTAssertTrue(r.logText.contains("decision key read from the Keychain"))
    }

    func testStopEndsTheDaemonWithSigtermAndWaitsForIt() throws {
        let r = try rig()
        let pidFile = r.dir.appendingPathComponent("pid"), cleaned = r.dir.appendingPathComponent("cleaned")
        let pidPart = r.dir.appendingPathComponent("pid.part")
        // A daemon that cleans up on SIGTERM (it removes daemon.json) takes a moment to do so.
        // The redirect would create the pid file empty before the trap is installed. Publish
        // it by rename only after the trap is in place and the pid line is complete.
        let program = try r.script("trap 'sleep 0.3; echo done > \"\(cleaned.path)\"; exit 0' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; while :; do sleep 0.05; done")
        let (s, done) = supervise(r, attempt: { r.start(program) })
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return isPublishedPid(raw)
        })
        let started = Date()
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertGreaterThan(Date().timeIntervalSince(started), 0.25, "it waited for the daemon's cleanup")
        XCTAssertTrue(FileManager.default.fileExists(atPath: cleaned.path), "the daemon ran its SIGTERM cleanup before the agent returned")
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        XCTAssertTrue(kill(pid, 0) != 0 && errno == ESRCH, "no daemon is left behind")
        XCTAssertEqual(s.starts, 1, "a stop is not followed by a restart")
    }

    func testThePidWaitRejectsEmptyPartialAndNonPositiveText() {
        let twentyDigits = "12345678901234567890"
        let twentyDigitsThatInt32WouldAccept = "00000000000000000001"
        let veryLong = String(repeating: "9", count: 128)
        let embeddedNul = "12\u{0}"
        for raw in ["", "\n", "0", "0\n", "-1", "12abc", "12\n\n", " 12",
                    "１２", "/tmp/pid", "12/34", twentyDigits, twentyDigitsThatInt32WouldAccept, veryLong,
                    embeddedNul, "\u{0}", "1\u{0}2"] {
            XCTAssertFalse(isPublishedPid(raw), raw.debugDescription)
        }
        XCTAssertTrue(isPublishedPid("12"))
        XCTAssertTrue(isPublishedPid("12\n"))
        XCTAssertEqual(embeddedNul.count, 3, "String holds an embedded NUL; the wait must still reject it")
    }

    func testADaemonThatIgnoresSigtermIsKilledAfterTheGrace() throws {
        let r = try rig()
        let pidFile = r.dir.appendingPathComponent("pid")
        let pidPart = r.dir.appendingPathComponent("pid.part")
        // Ignore SIGTERM, then publish the pid by rename. A redirect would create the pid
        // file empty before the trap is installed, and the wait must not treat that as ready.
        let program = try r.script("trap '' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; while :; do sleep 0.05; done")
        let (s, done) = supervise(r, attempt: { r.start(program) }, grace: 0.4)
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return isPublishedPid(raw)
        })
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        XCTAssertTrue(waitUntil(3) { kill(pid, 0) != 0 && errno == ESRCH }, "SIGKILL after the grace")
    }

    func testAnEmptyPidFileBeforeTheTrapIsNotReady() throws {
        let r = try rig()
        let pidFile = r.dir.appendingPathComponent("pid")
        let pidPart = r.dir.appendingPathComponent("pid.part")
        let go = r.dir.appendingPathComponent("go")
        // The redirect creates the pid file empty before the trap. The grace-test wait
        // (isPublishedPid, not file existence) must not treat that as ready. The loop is capped
        // at 5s so a missed `go` cannot spin.
        let program = try r.script(
            ": > '\(pidFile.path)'; i=0; "
                + "while [ ! -f '\(go.path)' ] && [ \"$i\" -lt 250 ]; do i=$((i + 1)); sleep 0.02; done; "
                + "trap '' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; "
                + "while :; do sleep 0.05; done")
        let (s, done) = supervise(r, attempt: { r.start(program) }, grace: 0.4)
        defer { s.stop() }
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return !isPublishedPid(raw)
        }, "the empty pid file exists before the trap")
        let empty = try String(contentsOf: pidFile, encoding: .utf8)
        XCTAssertFalse(isPublishedPid(empty), empty.debugDescription)
        XCTAssertTrue(empty.isEmpty)
        try Data("go\n".utf8).write(to: go)
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return isPublishedPid(raw)
        }, "the pid is published only after the trap")
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        XCTAssertTrue(waitUntil(3) { kill(pid, 0) != 0 && errno == ESRCH }, "SIGKILL after the grace")
    }

    func testADaemonThatIgnoresSigtermIsKilledWhenThePidPathHasASpace() throws {
        let r = try rig()
        let odd = r.dir.appendingPathComponent("名前 odd")
        try FileManager.default.createDirectory(at: odd, withIntermediateDirectories: true)
        let pidFile = odd.appendingPathComponent("pid")
        let pidPart = odd.appendingPathComponent("pid.part")
        XCTAssertTrue(pidFile.path.contains("名前 odd"))
        XCTAssertFalse(pidFile.path.contains("'"))
        XCTAssertFalse(pidFile.path.contains("\n"))
        // Single quotes keep the space and the non-ASCII directory component literal in /bin/sh.
        let program = try r.script(
            "trap '' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; while :; do sleep 0.05; done")
        let (s, done) = supervise(r, attempt: { r.start(program) }, grace: 0.4)
        defer { s.stop() }
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return isPublishedPid(raw)
        })
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        XCTAssertGreaterThan(pid, 0)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertTrue(waitUntil(3) { kill(pid, 0) != 0 && errno == ESRCH }, "SIGKILL after the grace")
    }

    func testStopReturnsDuringTheGraceAndLeavesNoProcess() throws {
        let r = try rig()
        let pidFile = r.dir.appendingPathComponent("pid")
        let pidPart = r.dir.appendingPathComponent("pid.part")
        let program = try r.script(
            "trap '' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; while :; do sleep 0.05; done")
        let (s, done) = supervise(r, attempt: { r.start(program) }, grace: 0.4)
        defer { s.stop() }
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return isPublishedPid(raw)
        })
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        let started = Date()
        s.stop()
        XCTAssertLessThan(Date().timeIntervalSince(started), 0.3, "stop() returns during the grace instead of waiting it out")
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
        XCTAssertTrue(waitUntil(3) { kill(pid, 0) != 0 && errno == ESRCH }, "the grace kill still leaves no daemon")
    }

    func testAStopDuringTheBackoffReturnsAtOnce() throws {
        let r = try rig()
        let program = try r.script("exit 1")
        let slow = RelaunchPolicy(base: 600, cap: 600, stableAfter: 3600)
        let (s, done) = supervise(r, attempt: { r.start(program) }, policy: slow)
        XCTAssertTrue(waitUntil { r.logText.contains("starting it again in 600 s") })
        let t = Date()
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
        XCTAssertLessThan(Date().timeIntervalSince(t), 2)
    }

    func testChangedSettingsRestartTheDaemonOnTheNewPair() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let saved = Box("old")
        let (s, done) = supervise(r, attempt: { r.start(program, fingerprint: saved.get()) }, fingerprint: { saved.get() })
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.4)
        XCTAssertEqual(s.starts, 1, "unchanged settings: left running")
        saved.set("new") // the daemon was built from "old"
        XCTAssertTrue(waitUntil { r.logText.contains("the app's Vani settings changed") }, r.logText)
        XCTAssertTrue(waitUntil { s.starts >= 2 }, "it started again from the new settings: \(r.logText)")
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testUnreadableSettingsDoNotRestartARunningDaemon() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let (s, done) = supervise(r, attempt: { r.start(program) }, fingerprint: { nil })
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(s.starts, 1)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testAKeyAddedAfterAKeylessStartRestartsTheDaemonOnce() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let present = Box("no")
        let (s, done) = supervise(r, attempt: { r.start(program, key: present.get() == "yes" ? .present : .notFound) },
                                  keyExists: { present.get() == "yes" })
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.4)
        XCTAssertEqual(s.starts, 1, "no key yet: left running")
        XCTAssertTrue(r.logText.contains("no decision key in the Keychain"))
        present.set("yes")
        XCTAssertTrue(waitUntil { s.starts >= 2 }, r.logText)
        Thread.sleep(forTimeInterval: 0.4)
        XCTAssertEqual(s.starts, 2, "started with the key: not restarted again")
        XCTAssertTrue(r.logText.contains("the decision key is now in the Keychain"))
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testAKeyThatFailedToReadIsNotRetriedBehindTheOwnersBack() throws {
        // A refused or unanswered read would prompt again: only the owner's toggle retries it.
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let (s, done) = supervise(r, attempt: { r.start(program, key: .failed("Keychain refused")) }, keyExists: { true })
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(s.starts, 1)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testAKeyRotatedInKeychainRestartsTheDaemonOnce() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let t1 = Date(timeIntervalSince1970: 1_700_000_000)
        let t2 = Date(timeIntervalSince1970: 1_700_000_120)
        let meta = MetadataBox(.present(modificationDate: t1))
        let (s, done) = supervise(r, attempt: { r.start(program, key: .present) },
                                  keyMetadata: { meta.get() })
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.35)
        XCTAssertEqual(s.starts, 1, "unchanged modification date: left running")
        meta.set(.present(modificationDate: t2))
        XCTAssertTrue(waitUntil { s.starts >= 2 }, r.logText)
        Thread.sleep(forTimeInterval: 0.35)
        XCTAssertEqual(s.starts, 2, "restarted once for the rotated key")
        XCTAssertTrue(r.logText.contains("the decision key changed in the Keychain"), r.logText)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testAKeyRemovedFromKeychainRestartsTheDaemonOnce() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let t1 = Date(timeIntervalSince1970: 1_700_000_000)
        let meta = MetadataBox(.present(modificationDate: t1))
        let (s, done) = supervise(r, attempt: {
            let outcome: DraftRunner.KeyOutcome = meta.get() == .missing ? .notFound : .present
            return r.start(program, key: outcome)
        }, keyMetadata: { meta.get() })
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.35)
        XCTAssertEqual(s.starts, 1, "present key unchanged: left running")
        meta.set(.missing)
        XCTAssertTrue(waitUntil { s.starts >= 2 }, r.logText)
        Thread.sleep(forTimeInterval: 0.35)
        XCTAssertEqual(s.starts, 2, "restarted once after removal and stays running keyless")
        XCTAssertTrue(r.logText.contains("the decision key was removed from the Keychain"), r.logText)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testATimedOutKeyMetadataCheckDoesNotRestartTheDaemon() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        let (s, done) = supervise(r, attempt: { r.start(program, key: .present) },
                                  keyMetadata: { Thread.sleep(forTimeInterval: 1.2); return .missing },
                                  watch: 0.05, watchBound: 0.2)
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 1.6)
        XCTAssertEqual(s.starts, 1, r.logText)
        XCTAssertFalse(r.logText.contains("the decision key was removed from the Keychain"), r.logText)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
    }

    func testRestartReasonDetectsKeyAddRotateRemoveAndIgnoresTimeout() throws {
        let r = try rig()
        let t1 = Date(timeIntervalSince1970: 1_700_000_000)
        let t2 = Date(timeIntervalSince1970: 1_700_000_060)
        let meta = MetadataBox(.missing)
        let s = ScheduleSupervisor(attempt: { .cannotStart("unused", log: r.log) },
                                   currentFingerprint: { "fp" },
                                   keyMetadata: { meta.get() },
                                   fallbackLog: r.log,
                                   watchBound: 0.2)
        // Added
        meta.set(.present(modificationDate: t1))
        XCTAssertNotNil(s.restartReason(.notFound, "fp", startedKey: .missing))
        // Unchanged
        XCTAssertNil(s.restartReason(.present, "fp", startedKey: .present(modificationDate: t1)))
        // Rotated
        meta.set(.present(modificationDate: t2))
        XCTAssertNotNil(s.restartReason(.present, "fp", startedKey: .present(modificationDate: t1)))
        // Removed
        meta.set(.missing)
        XCTAssertNotNil(s.restartReason(.present, "fp", startedKey: .present(modificationDate: t2)))
        // Timed-out check returns nil
        let hanging = ScheduleSupervisor(attempt: { .cannotStart("unused", log: r.log) },
                                         currentFingerprint: { "fp" },
                                         keyMetadata: { Thread.sleep(forTimeInterval: 0.8); return .missing },
                                         fallbackLog: r.log,
                                         watchBound: 0.1)
        XCTAssertNil(hanging.restartReason(.present, "fp", startedKey: .present(modificationDate: t1)))
    }

    func testStopSignalsTheChildWhileAWatchCheckIsStuck() throws {
        let r = try rig()
        let cleaned = r.dir.appendingPathComponent("cleaned")
        let program = try r.script("trap 'echo done > \"\(cleaned.path)\"; exit 0' TERM; while :; do sleep 0.05; done")
        // The watch check outlives the assertion. The child is signalled in time only if
        // stop() itself SIGTERMs it, not when that check returns.
        let (s, done) = supervise(r, attempt: { r.start(program) },
                                  fingerprint: { Thread.sleep(forTimeInterval: 30); return "fp" },
                                  watch: 0.05, watchBound: 8)
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 0.15) // the watch check is inside the stuck fingerprint
        let started = Date()
        s.stop()
        s.stop() // a second signal must not crash or start another daemon
        XCTAssertTrue(waitUntil(2) { FileManager.default.fileExists(atPath: cleaned.path) },
                      "stop must SIGTERM while the watch check is stuck: \(r.logText)")
        XCTAssertLessThan(Date().timeIntervalSince(started), 2)
        XCTAssertEqual(done.wait(timeout: .now() + 12), .success)
        XCTAssertEqual(s.starts, 1)
    }

    /// The class of leak behind ft-e331: a test that ends without calling stop() (a failed wait, a
    /// throwing XCTUnwrap) used to leave its SIGTERM-ignoring daemon script running. The check is
    /// registered first, so it runs last (teardown blocks run in reverse order), after supervise's own.
    func testASupervisedDaemonIsReapedWhenTheTestEndsWithoutStopping() throws {
        let r = try rig()
        let pidFile = r.dir.appendingPathComponent("pid"), pidPart = r.dir.appendingPathComponent("pid.part")
        let pidSeen = Box("")
        addTeardownBlock {
            let pid = Int32(pidSeen.get()) ?? 0
            XCTAssertGreaterThan(pid, 0, "the test never saw the daemon's pid")
            XCTAssertTrue(pollUntil(8) { kill(pid, 0) != 0 && errno == ESRCH }, "the daemon script outlived its test")
            if pid > 0 { _ = kill(pid, SIGKILL) } // this test's own child, should the assertion above fail
        }
        let program = try r.script("trap '' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; while :; do sleep 0.05; done")
        let (s, _) = supervise(r, attempt: { r.start(program) }, grace: 30)
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8), isPublishedPid(raw) else { return false }
            pidSeen.set(raw.trimmingCharacters(in: .whitespacesAndNewlines))
            return true
        })
        XCTAssertEqual(s.starts, 1)
        // No stop(), no done.wait(): the test ends with the daemon up.
    }

    func testForceStopChildKillsADaemonThatIgnoresSigterm() throws {
        let r = try rig()
        let pidFile = r.dir.appendingPathComponent("pid")
        let pidPart = r.dir.appendingPathComponent("pid.part")
        let go = r.dir.appendingPathComponent("go")
        // The empty pid file exists first and the trap is installed only when `go` appears, so the
        // window between "file exists" and "SIGTERM is ignored" is held open by the test. The pid is
        // published by rename after the trap; the wait must not take the empty file for ready. The
        // loop is capped at 5s so a missed `go` cannot spin.
        let program = try r.script(
            ": > '\(pidFile.path)'; i=0; "
                + "while [ ! -f '\(go.path)' ] && [ \"$i\" -lt 250 ]; do i=$((i + 1)); sleep 0.02; done; "
                + "trap '' TERM; echo $$ > '\(pidPart.path)'; /bin/mv '\(pidPart.path)' '\(pidFile.path)'; "
                + "while :; do sleep 0.05; done")
        let slow = RelaunchPolicy(base: 30, cap: 30, stableAfter: 300)
        let (s, done) = supervise(r, attempt: { r.start(program) }, policy: slow, watch: 60, grace: 30)
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return !isPublishedPid(raw)
        }, "the empty pid file exists before the trap")
        try Data("go\n".utf8).write(to: go)
        XCTAssertTrue(waitUntil {
            guard let raw = try? String(contentsOf: pidFile, encoding: .utf8) else { return false }
            return isPublishedPid(raw)
        }, "the pid is published only after the trap")
        let pid = try XCTUnwrap(Int32(String(contentsOf: pidFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)))
        addTeardownBlock { _ = kill(pid, SIGKILL) } // this test's own child, should the code under test leave it
        let started = Date()
        s.forceStopChild()
        XCTAssertTrue(waitUntil(2) { kill(pid, 0) != 0 && errno == ESRCH }, "SIGKILL without waiting out the grace")
        XCTAssertLessThan(Date().timeIntervalSince(started), 2)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
    }

    func testAConfigRestartStartsAgainImmediatelyAfterTheDaemonHasLived() throws {
        let r = try rig()
        let slow = RelaunchPolicy(base: 30, cap: 30, stableAfter: 300)
        let program = try r.script("sleep 1.5; exit 75")
        let (s, done) = supervise(r, attempt: { r.start(program) }, policy: slow)
        XCTAssertTrue(waitUntil(8) { s.starts >= 2 }, r.logText)
        XCTAssertTrue(r.logText.contains(ScheduleAgentConstants.configRestartNote), r.logText)
        XCTAssertFalse(r.logText.contains("starting it again in 30"), r.logText)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 10), .success)
    }

    func testAnImmediateConfigRestartUsesBackoff() throws {
        let r = try rig()
        let policy = RelaunchPolicy(base: 0.4, cap: 0.4, stableAfter: 60)
        let program = try r.script("exit 75")
        let (s, done) = supervise(r, attempt: { r.start(program) }, policy: policy, watch: 60)
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        let marked = Date()
        XCTAssertTrue(waitUntil(3) { s.starts >= 2 }, r.logText)
        XCTAssertGreaterThanOrEqual(Date().timeIntervalSince(marked), 0.3, "the first gap is the backoff, not an immediate restart: \(r.logText)")
        XCTAssertTrue(r.logText.contains("starting it again in"), r.logText)
        XCTAssertFalse(r.logText.contains(ScheduleAgentConstants.configRestartNote), r.logText)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
    }

    func testAWatchCheckThatHangsDoesNotRestartTheDaemon() throws {
        let r = try rig()
        let program = try r.script("exec sleep 30")
        // Longer than the bound, and the value would restart the daemon if the check were awaited.
        let (s, done) = supervise(r, attempt: { r.start(program, fingerprint: "old") },
                                  fingerprint: { Thread.sleep(forTimeInterval: 1.2); return "new" },
                                  watch: 0.05, watchBound: 0.2)
        XCTAssertTrue(waitUntil { s.starts >= 1 })
        Thread.sleep(forTimeInterval: 1.6)
        XCTAssertEqual(s.starts, 1, r.logText)
        XCTAssertFalse(r.logText.contains("the app's Vani settings changed"), r.logText)
        s.stop()
        XCTAssertEqual(done.wait(timeout: .now() + 5), .success)
    }

    func testAMissingStoreIsLoggedAsAFixedLine() throws {
        let r = try rig()
        ScheduleAgent.reportStoreFailure(to: r.log)
        XCTAssertTrue(r.logText.contains(ScheduleAgentConstants.storeFailureLine), r.logText)
        XCTAssertFalse(r.logText.contains("/Users/"), r.logText)
        XCTAssertFalse(r.logText.contains("HAUHVD8M37"), r.logText)
    }

    // MARK: shipped files

    private var macos: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    }

    func testInspectRefusesABundleThatCannotRegisterThisAgent() throws {
        let root = try tempDir(self)
        let app = root.appendingPathComponent("App.app")
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .absent)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: root.appendingPathComponent("missing.app")), .absent)

        let wrong = root.appendingPathComponent("Wrong.app/Contents/Resources", isDirectory: true)
        try FileManager.default.createDirectory(at: wrong, withIntermediateDirectories: true)
        try Data("not the agent".utf8).write(to: wrong.appendingPathComponent(ScheduleAgentConstants.plistName))
        XCTAssertEqual(ScheduleAgent.inspect(bundle: root.appendingPathComponent("Wrong.app")), .absent,
                       "the plist has to be in Contents/Library/LaunchAgents")

        try FileManager.default.createDirectory(at: agentsDir(app), withIntermediateDirectories: true)
        let plist = plistURL(app)
        try FileManager.default.createDirectory(at: plist, withIntermediateDirectories: true)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is not a file."))
        try FileManager.default.removeItem(at: plist)

        try FileManager.default.createSymbolicLink(at: plist, withDestinationURL: root.appendingPathComponent("no-such-plist"))
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is outside this copy of the app."))
        try FileManager.default.removeItem(at: plist)

        // A dangling link whose target would still be inside the bundle is simply missing.
        let insideMissing = app.appendingPathComponent("Contents/Helpers/missing-plist")
        try FileManager.default.createSymbolicLink(at: plist, withDestinationURL: insideMissing)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .absent)
        try FileManager.default.removeItem(at: plist)

        // A good plist that lives outside is not made registrable by a link, and is not read as this bundle's.
        let outside = root.appendingPathComponent("real.plist")
        try schedulePlist([:]).write(to: outside)
        try FileManager.default.createSymbolicLink(at: plist, withDestinationURL: outside)
        try executableHelper(in: app)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is outside this copy of the app."))
        try FileManager.default.removeItem(at: plist)

        try Data().write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is empty."))
        try Data("not a plist".utf8).write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is not a property list."))
        let array = try PropertyListSerialization.data(fromPropertyList: ["nope"], format: .xml, options: 0)
        try array.write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is not a dictionary."))
        try Data(count: ScheduleAgent.plistByteCap).write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is not a property list."))
        try Data(count: ScheduleAgent.plistByteCap + 1).write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is larger than 64 KiB."))

        try schedulePlist([:]).write(to: plist)
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: plist.path)
        defer { try? FileManager.default.setAttributes([.posixPermissions: 0o644], ofItemAtPath: plist.path) }
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist could not be read."))
    }

    func testInspectAcceptsOnlyThisAgentsPlistAndAnInsideExecutableHelper() throws {
        let root = try tempDir(self)
        let app = root.appendingPathComponent("App.app")
        try FileManager.default.createDirectory(at: agentsDir(app), withIntermediateDirectories: true)
        let plist = plistURL(app)

        try schedulePlist(["MachServices": [String: String]()]).write(to: plist)
        try executableHelper(in: app)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app),
                       .unusable("The schedule agent plist contains MachServices, so it was not registered."))
        try schedulePlist(["EnvironmentVariables": [String: String](), "MachServices": [String: String]()]).write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app),
                       .unusable("The schedule agent plist contains EnvironmentVariables, so it was not registered."))
        try schedulePlist(["Label": "other.agent"]).write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist is not the schedule agent."))
        try schedulePlist(["BundleProgram": "/usr/bin/true"]).write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent plist does not name its helper."))

        try schedulePlist([:]).write(to: plist)
        let helper = helperURL(app)
        try FileManager.default.removeItem(at: helper)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent helper is not in this copy of the app."))

        try FileManager.default.createDirectory(at: helper, withIntermediateDirectories: true)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent helper is not a file."))
        try FileManager.default.removeItem(at: helper)

        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: helper)
        try FileManager.default.setAttributes([.posixPermissions: 0o644], ofItemAtPath: helper.path)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent helper cannot be run."))
        try FileManager.default.removeItem(at: helper)
        try FileManager.default.createSymbolicLink(at: helper, withDestinationURL: URL(fileURLWithPath: "/bin/echo"))
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .unusable("The schedule agent helper is outside this copy of the app."))

        try FileManager.default.removeItem(at: helper)
        try executableHelper(in: app)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .ready)

        // A link to a good plist that resolves inside the bundle is this bundle's plist.
        let inner = agentsDir(app).appendingPathComponent("inner.plist")
        try schedulePlist([:]).write(to: inner)
        try FileManager.default.removeItem(at: plist)
        try FileManager.default.createSymbolicLink(at: plist, withDestinationURL: inner)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .ready)

        try FileManager.default.removeItem(at: plist)
        let binary = try PropertyListSerialization.data(fromPropertyList: scheduleFields([:]), format: .binary, options: 0)
        try binary.write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .ready)

        let shipped = try Data(contentsOf: macos.appendingPathComponent("Support/LaunchAgents/\(ScheduleAgentConstants.plistName)"))
        try shipped.write(to: plist)
        XCTAssertEqual(ScheduleAgent.inspect(bundle: app), .ready, "the shipped schedule agent plist has to stay registrable")
    }

    func testPlaceRefusesPathsThatLeaveTheBundle() throws {
        let root = try tempDir(self)
        let app = root.appendingPathComponent("App.app")
        let relative = "Contents/Library/LaunchAgents/note.txt"
        let file = app.appendingPathComponent(relative)
        try FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data("ok".utf8).write(to: file)
        guard case .file = BundleMember.place(bundle: app, relative: relative) else {
            return XCTFail("a regular file inside the bundle")
        }
        for bad in ["Contents/../\(relative)", "Contents/./Library/LaunchAgents/note.txt",
                    "Contents//Library/LaunchAgents/note.txt", "", "Contents/Library/LaunchAgents/a\0b"] {
            XCTAssertEqual(BundleMember.place(bundle: app, relative: bad), .absent, bad)
        }

        for sibling in ["App.app.evil", "App.app2"] {
            let dir = root.appendingPathComponent(sibling)
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            let payload = dir.appendingPathComponent("payload")
            try Data("no".utf8).write(to: payload)
            try FileManager.default.removeItem(at: file)
            try FileManager.default.createSymbolicLink(at: file, withDestinationURL: payload)
            XCTAssertEqual(BundleMember.place(bundle: app, relative: relative), .outside, sibling)
        }

        try FileManager.default.removeItem(at: file)
        try FileManager.default.createSymbolicLink(atPath: file.path, withDestinationPath: "../../../../missing-outside")
        XCTAssertEqual(BundleMember.place(bundle: app, relative: relative), .outside,
                       "a dangling relative link that climbs out is outside, not missing")

        let contents = app.appendingPathComponent("Contents")
        try FileManager.default.removeItem(at: contents)
        let evil = root.appendingPathComponent("evil/Library/LaunchAgents", isDirectory: true)
        try FileManager.default.createDirectory(at: evil, withIntermediateDirectories: true)
        let evilFile = evil.appendingPathComponent("note.txt")
        try Data(count: 1024 * 1024).write(to: evilFile)
        try FileManager.default.createSymbolicLink(at: contents, withDestinationURL: root.appendingPathComponent("evil"))
        XCTAssertEqual(BundleMember.place(bundle: app, relative: relative), .outside)
        try FileManager.default.removeItem(at: evilFile)
        XCTAssertEqual(BundleMember.place(bundle: app, relative: relative), .outside,
                       "the same link with nothing at the far end is still outside")

        try FileManager.default.removeItem(at: contents)
        try FileManager.default.createDirectory(at: file.deletingLastPathComponent(), withIntermediateDirectories: true)
        try FileManager.default.createSymbolicLink(atPath: file.path, withDestinationPath: "note.txt")
        XCTAssertEqual(BundleMember.place(bundle: app, relative: relative), .notFile, "a link to itself is not a file")
    }

    func testNotFoundLinePrefersABoundedError() {
        XCTAssertEqual(AgentCopy.notFoundLine(error: "no\npe", plistInside: true), "Could not register the login agent: no pe")
        XCTAssertEqual(AgentCopy.notFoundLine(error: "", plistInside: true),
                       "Not registered yet. Vani Apply registers it when it opens.")
        XCTAssertEqual(AgentCopy.notFoundLine(error: nil, plistInside: true),
                       "Not registered yet. Vani Apply registers it when it opens.")
        XCTAssertEqual(AgentCopy.notFoundLine(error: nil, plistInside: false),
                       "Not found in this copy of the app; rebuild it with scripts/bundle.sh.")
        let long = AgentCopy.notFoundLine(error: String(repeating: "y", count: 500), plistInside: false)
        XCTAssertTrue(long.hasPrefix("Could not register the login agent: "))
        XCTAssertTrue(long.hasSuffix("…"))
        XCTAssertLessThanOrEqual(long.count, "Could not register the login agent: ".count + BoundedText.cap + 1)
        XCTAssertFalse(long.contains("\n"))
    }

    private func agentsDir(_ app: URL) -> URL {
        app.appendingPathComponent("Contents/Library/LaunchAgents", isDirectory: true)
    }

    private func plistURL(_ app: URL) -> URL {
        agentsDir(app).appendingPathComponent(ScheduleAgentConstants.plistName)
    }

    private func helperURL(_ app: URL) -> URL {
        app.appendingPathComponent("Contents/Helpers/\(ScheduleAgentConstants.helperName)")
    }

    private func scheduleFields(_ extra: [String: Any]) -> [String: Any] {
        var fields: [String: Any] = [
            "Label": ScheduleAgentConstants.label,
            "BundleProgram": "Contents/Helpers/\(ScheduleAgentConstants.helperName)",
        ]
        for (key, value) in extra { fields[key] = value }
        return fields
    }

    private func schedulePlist(_ extra: [String: Any]) throws -> Data {
        try PropertyListSerialization.data(fromPropertyList: scheduleFields(extra), format: .xml, options: 0)
    }

    private func executableHelper(in app: URL) throws {
        let helper = helperURL(app)
        try FileManager.default.createDirectory(at: helper.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: helper)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: helper.path)
    }

    func testThePlistRegistersAHelperThatListensOnNothingAndHoldsNoKey() throws {
        let url = macos.appendingPathComponent("Support/LaunchAgents/\(ScheduleAgentConstants.plistName)")
        let data = try Data(contentsOf: url)
        let plist = try XCTUnwrap(PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any])
        XCTAssertEqual(plist["Label"] as? String, ScheduleAgentConstants.label)
        XCTAssertEqual(plist["BundleProgram"] as? String, "Contents/Helpers/\(ScheduleAgentConstants.helperName)")
        XCTAssertEqual(plist["RunAtLoad"] as? Bool, true)
        XCTAssertEqual((plist["KeepAlive"] as? [String: Any])?["SuccessfulExit"] as? Bool, false,
                       "restart the helper after a crash; a clean exit (turning the switch off) stays down")
        XCTAssertGreaterThanOrEqual(plist["ThrottleInterval"] as? Int ?? 0, 10)
        XCTAssertGreaterThan(Double(plist["ExitTimeOut"] as? Int ?? 0), ScheduleAgentConstants.stopGrace,
                             "launchd must not kill the helper before the daemon's grace is up")
        // Nothing widens access: no listener of any kind, and no key or environment in the job.
        for forbidden in ["MachServices", "Sockets", "EnvironmentVariables", "ProgramArguments", "StandardOutPath", "StandardErrorPath", "WatchPaths"] {
            XCTAssertNil(plist[forbidden], "\(forbidden) must not be in the schedule agent's plist")
        }
        let text = try XCTUnwrap(String(data: data, encoding: .utf8))
        for secret in ["OPENROUTER", "ANTHROPIC", "sk-"] { XCTAssertFalse(text.contains(secret), secret) }
    }

    func testTheBundleScriptCopiesAndSignsTheHelperAndItsPlist() throws {
        let script = try String(contentsOf: macos.appendingPathComponent("scripts/bundle.sh"), encoding: .utf8)
        for want in ["cp \"$BIN/vani-schedule-agent\" \"$APP/Contents/Helpers/vani-schedule-agent\"",
                     "Support/LaunchAgents/dev.vbcr.vani.schedule.agent.plist\" \"$APP/Contents/Library/LaunchAgents/\"",
                     "--identifier dev.vbcr.vani.schedule.agent \"$APP/Contents/Helpers/vani-schedule-agent\""] {
            XCTAssertTrue(script.contains(want), "bundle.sh lacks: \(want)")
        }
        let package = try String(contentsOf: macos.appendingPathComponent("Package.swift"), encoding: .utf8)
        XCTAssertTrue(package.contains("vani-schedule-agent"))
        // The helper reads the settings in the App Group store: it is signed with the group entitlement only.
        let ent = try String(contentsOf: macos.appendingPathComponent("Support/Group.entitlements"), encoding: .utf8)
        XCTAssertTrue(ent.contains("com.apple.security.application-groups"))
        XCTAssertFalse(ent.contains("network.server"), "no listener entitlement")
    }

    func testTheHelperIsTheOnlyPlaceTheDaemonIsStartedFromAndItReadsNoSocket() throws {
        let main = try String(contentsOf: macos.appendingPathComponent("Sources/vani-schedule-agent/main.swift"), encoding: .utf8)
        for forbidden in ["NSXPCListener", "machServiceName", "socket(", "bind(", "listen(", "URLSession"] {
            XCTAssertFalse(main.contains(forbidden), "the schedule agent must not listen or connect: \(forbidden)")
        }
    }
}

/// `waitUntil` without `self`, for teardown blocks, which must not capture the test case.
private func pollUntil(_ timeout: TimeInterval, _ condition: () -> Bool) -> Bool {
    let end = Date().addingTimeInterval(timeout)
    while Date() < end { if condition() { return true }; Thread.sleep(forTimeInterval: 0.02) }
    return condition()
}

private final class Counter: @unchecked Sendable {
    private let lock = NSLock()
    private var n = 0
    func bump() { lock.lock(); n += 1; lock.unlock() }
    var value: Int { lock.lock(); defer { lock.unlock() }; return n }
}

private final class Box: @unchecked Sendable {
    private let lock = NSLock()
    private var v: String
    init(_ v: String) { self.v = v }
    func get() -> String { lock.lock(); defer { lock.unlock() }; return v }
    func set(_ new: String) { lock.lock(); v = new; lock.unlock() }
}

private final class MetadataBox: @unchecked Sendable {
    private let lock = NSLock()
    private var v: Keychain.ItemMetadata?
    init(_ v: Keychain.ItemMetadata?) { self.v = v }
    func get() -> Keychain.ItemMetadata? { lock.lock(); defer { lock.unlock() }; return v }
    func set(_ new: Keychain.ItemMetadata?) { lock.lock(); v = new; lock.unlock() }
}
