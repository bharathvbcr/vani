import Foundation
import XCTest
@testable import VaniApplyKit

/// The vani agent's resident `vani answers serve` (SimilarResident.swift) against a fake vani: the resident answers and
/// is kept; every failure falls back to the one-shot once, within the same budget; a process that does not answer by
/// the hard limit is killed and the next request starts a fresh one; a replaced binary is never asked; the off switch;
/// and the process ends with its owner. No model is loaded: the fake is a shell script.
final class SimilarResidentTests: XCTestCase {
    private let r3 = SimilarOp.Request(texts: ["value", "option one", "option two"], split: 1, isPrivate: true, minCos: 0)
    static let reply = #"{"available":true,"model":"m","split":1,"private":true,"pairs":[{"a":0,"b":1,"cos":0.93,"tier":"possible"}]}"#

    /// A fake vani in a directory of its own. As `answers serve` it appends its pid to `pids` and its arguments to
    /// `serveargs`, answers hello as the file `hello` says (ok, held: once the file `hellorelease` exists, stubborn: ignores SIGTERM and
    /// stays a while after its stdin closes, mute: never answers and is as stubborn, proto2, nosimilar, die), and each similar request as the file `mode` says
    /// at that moment (answer, slow, held: once the file `release` exists, die, hang, hangterm, malformed, error,
    /// restart), appending the request line to `requests`; its first answer says warm false, the later ones true. As `answers similar` it
    /// appends its arguments to `oneshots` and prints the reply.
    struct Fake {
        let dir: URL
        var vani: URL { dir.appendingPathComponent("vani") }
        func lines(_ name: String) -> [String] {
            guard let s = try? String(contentsOf: dir.appendingPathComponent(name), encoding: .utf8) else { return [] }
            return s.split(separator: "\n").map(String.init)
        }
        var pids: [Int32] { lines("pids").compactMap { Int32($0) } }
        var oneshots: [String] { lines("oneshots") }
        var requests: [String] { lines("requests") }
        func set(_ name: String, _ value: String) throws {
            try Data((value + "\n").utf8).write(to: dir.appendingPathComponent(name))
        }
    }

    static func script(_ dir: URL, version: String = "1") -> String {
        let ok = #"printf '{"id":"%s","ok":true,"result":%s,"warm":%s}\n' "$id" '\#(reply)' "$w""#
        return #"""
        #!/bin/sh
        # fake vani version \#(version)
        d='\#(dir.path)'
        if [ "$2" = serve ]; then
          echo $$ >> "$d/pids"
          printf '%s\n' "$*" >> "$d/serveargs"
          hello=$(cat "$d/hello" 2>/dev/null || echo ok)
          case "$hello" in stubborn|mute) trap '' TERM ;; esac
          n=0
          while IFS= read -r line; do
            id=$(printf '%s' "$line" | /usr/bin/sed -n 's/^{"id":"\([^"]*\)".*/\1/p')
            case "$line" in
              *'"op":"hello"'*)
                case "$hello" in
                  ok|stubborn) printf '{"id":"%s","ok":true,"result":{"protocol":1,"ops":["hello","similar"],"idle_exit_ms":120000}}\n' "$id" ;;
                  mute) ;;
                  held) while [ ! -f "$d/hellorelease" ]; do /bin/sleep 0.02; done; printf '{"id":"%s","ok":true,"result":{"protocol":1,"ops":["hello","similar"],"idle_exit_ms":120000}}\n' "$id" ;;
                  proto2) printf '{"id":"%s","ok":true,"result":{"protocol":2,"ops":["hello","similar"]}}\n' "$id" ;;
                  nosimilar) printf '{"id":"%s","ok":true,"result":{"protocol":1,"ops":["hello"]}}\n' "$id" ;;
                  die) exit 1 ;;
                esac ;;
              *'"op":"similar"'*)
                printf '%s\n' "$line" >> "$d/requests"
                mode=$(cat "$d/mode" 2>/dev/null || echo answer)
                w=false; [ $n -gt 0 ] && w=true; n=$((n+1))
                case "$mode" in
                  answer) \#(ok) ;;
                  slow) /bin/sleep 2; \#(ok) ;;
                  held) while [ ! -f "$d/release" ]; do /bin/sleep 0.05; done; \#(ok) ;;
                  die) exit 1 ;;
                  hang) exec /bin/sleep 30 ;;
                  hangterm) trap '' TERM; exec /bin/sleep 30 ;;
                  malformed) echo 'not json' ;;
                  error) printf '{"id":"%s","ok":false,"error":{"code":"E_INTERNAL","message":"fake"}}\n' "$id" ;;
                  restart) printf '{"id":"%s","ok":false,"error":{"code":"E_RESTART","message":"fake","retryable":true}}\n' "$id"; exit 0 ;;
                esac ;;
            esac
          done
          echo eof >> "$d/eof"
          case "$hello" in stubborn|mute) exec /bin/sleep 30 ;; esac
          exit 0
        fi
        printf '%s\n' "$*" >> "$d/oneshots"
        cat > /dev/null
        printf '%s\n' '\#(reply)'
        """#
    }

    func fake() throws -> Fake {
        let dir = try tempDir(self)
        let f = Fake(dir: dir)
        try Data(Self.script(dir).utf8).write(to: f.vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: f.vani.path)
        return f
    }

    /// A resident for `f`, stopped when the test ends.
    func resident(_ f: Fake, binary: URL? = nil) -> SimilarResident {
        let r = SimilarResident(binary: binary ?? f.vani, configPath: nil, stateDir: nil)
        addTeardownBlock { r.stop() }
        return r
    }

    private func timing(_ reply: [String: Any]) -> SimilarOp.Timing? { SimilarOp.Timing(reply["timing"]) }

    /// Gone and reaped: kill(pid, 0) succeeds on a zombie, so ESRCH is the proof.
    private func gone(_ pid: Int32, within seconds: Double = 5) -> Bool {
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            if kill(pid, 0) == -1, errno == ESRCH { return true }
            Thread.sleep(forTimeInterval: 0.02)
        }
        return false
    }

    func testTheResidentAnswersAndKeepsItsProcess() throws {
        let f = try fake()
        let labels = SimilarLabels(vaniBinary: f.vani, timeout: SimilarOp.processSeconds, resident: resident(f))
        var warms: [Bool?] = []
        for _ in 0..<3 {
            let r = labels.similar(r3)
            XCTAssertEqual(r["available"] as? Bool, true, "\(r)")
            XCTAssertEqual((r["pairs"] as? [[String: Any]])?.count, 1)
            XCTAssertEqual(timing(r)?.via, .resident)
            warms.append(timing(r)?.warm)
        }
        XCTAssertEqual(warms, [false, true, true])
        XCTAssertEqual(f.pids.count, 1, "one process answered every request")
        XCTAssertEqual(f.oneshots, [], "no one-shot ran")
        XCTAssertEqual(f.lines("serveargs"), ["answers serve --timeout \(SimilarOp.vaniSeconds)s"])
        // The request's params are exactly the one-shot's stdin.
        let sent = String(decoding: SimilarOp.data(r3), as: UTF8.self)
        XCTAssertEqual(f.requests.count, 3)
        XCTAssertTrue(f.requests.allSatisfy { $0.hasSuffix(#""params":"# + sent + "}") }, "\(f.requests)")
    }

    /// Each way the resident can fail is answered by the one-shot, run once, and the timing says fallback.
    func testEachFailureFallsBackOnceToTheOneShot() throws {
        let cases: [(hello: String, mode: String)] = [
            ("die", "answer"), ("proto2", "answer"), ("nosimilar", "answer"),
            ("ok", "die"), ("ok", "malformed"), ("ok", "error"), ("ok", "restart"),
        ]
        for c in cases {
            let f = try fake()
            try f.set("hello", c.hello)
            try f.set("mode", c.mode)
            let r = SimilarLabels(vaniBinary: f.vani, timeout: SimilarOp.processSeconds, resident: resident(f)).similar(r3)
            XCTAssertEqual(r["available"] as? Bool, true, "\(c): \(r)")
            XCTAssertEqual(timing(r)?.via, .fallback, "\(c)")
            XCTAssertNil(timing(r)?.warm, "\(c)")
            XCTAssertEqual(f.oneshots.count, 1, "\(c): one one-shot")
            XCTAssertTrue(f.oneshots.allSatisfy { $0.hasPrefix("answers similar --json --timeout ") }, "\(f.oneshots)")
        }
        // A binary that cannot start: the resident and the one-shot both fail, and the reply says the check did not run.
        let missing = URL(fileURLWithPath: "/nonexistent/vani")
        let res = SimilarResident(binary: missing, configPath: nil, stateDir: nil)
        let r = SimilarLabels(vaniBinary: missing, timeout: SimilarOp.processSeconds, resident: res).similar(r3)
        XCTAssertEqual(r["available"] as? Bool, false)
        XCTAssertEqual(timing(r)?.via, .fallback)
        XCTAssertEqual(res.starts, 0)
    }

    /// A resident that has not answered by the hard limit is stopped even when it ignores SIGTERM, the reply comes at
    /// the limit, and the next request starts a fresh process.
    func testAProcessThatMissesTheHardLimitIsKilledAndTheNextStartsFresh() throws {
        let f = try fake()
        try f.set("mode", "hangterm")
        let res = resident(f)
        let labels = SimilarLabels(vaniBinary: f.vani, timeout: 2, resident: res)
        let started = Date()
        let r = labels.similar(r3)
        let took = Date().timeIntervalSince(started)
        XCTAssertGreaterThanOrEqual(took, 1.9)
        XCTAssertLessThan(took, 3, "the reply waited past the hard limit")
        XCTAssertEqual(r["available"] as? Bool, false, "no time was left for the one-shot: \(r)")
        XCTAssertEqual(timing(r)?.via, .fallback)
        XCTAssertEqual(f.oneshots, [])
        let first = try XCTUnwrap(f.pids.first)
        XCTAssertTrue(gone(first), "the hung process (ignoring SIGTERM) was left running")
        try f.set("mode", "answer")
        let again = labels.similar(r3)
        XCTAssertEqual(again["available"] as? Bool, true, "\(again)")
        XCTAssertEqual(timing(again)?.via, .resident)
        XCTAssertEqual(f.pids.count, 2, "a fresh process answered")
    }

    /// A request that finds another in flight is not queued behind it: it runs the one-shot at once.
    func testARequestIsNeverQueuedBehindAnother() throws {
        let f = try fake()
        let res = resident(f)
        let labels = SimilarLabels(vaniBinary: f.vani, timeout: SimilarOp.processSeconds, resident: res)
        XCTAssertEqual(timing(labels.similar(r3))?.via, .resident) // started and warm
        try f.set("mode", "held")
        let first = expectation(description: "the slow request")
        let firstReply = ReplyBox()
        Thread.detachNewThread {
            firstReply.set(labels.similar(self.r3))
            first.fulfill()
        }
        let end = Date().addingTimeInterval(5)
        while f.requests.count < 2, Date() < end { Thread.sleep(forTimeInterval: 0.02) }
        let started = Date()
        let second = labels.similar(r3)
        XCTAssertLessThan(Date().timeIntervalSince(started), 1.5, "the second request waited for the first")
        XCTAssertEqual(timing(second)?.via, .fallback)
        XCTAssertEqual(second["available"] as? Bool, true)
        try f.set("release", "go") // the first is answered only now, after the second was checked
        wait(for: [first], timeout: 10)
        XCTAssertEqual(timing(firstReply.value)?.via, .resident)
        XCTAssertEqual(f.oneshots.count, 1)
    }

    /// A process started from a binary that has since been replaced is never asked: the next request stops it and starts
    /// one from the new file, and the agent's sweep stops one that no request reaches.
    func testAReplacedBinaryIsNeverAsked() throws {
        let f = try fake()
        let res = resident(f)
        let labels = SimilarLabels(vaniBinary: f.vani, timeout: SimilarOp.processSeconds, resident: res)
        XCTAssertEqual(timing(labels.similar(r3))?.via, .resident)
        let old = try XCTUnwrap(f.pids.first)
        try replace(f, version: "2")
        let r = labels.similar(r3)
        XCTAssertEqual(timing(r)?.via, .resident)
        XCTAssertEqual(timing(r)?.warm, false, "the new process had no model loaded")
        XCTAssertEqual(f.pids.count, 2)
        XCTAssertTrue(gone(old), "the process from the replaced binary was left running")

        let newer = try XCTUnwrap(f.pids.last)
        try replace(f, version: "3")
        res.stopIfReplaced()
        XCTAssertTrue(gone(newer), "the sweep left a process from a replaced binary running")
        XCTAssertNil(res.pid)
    }

    private func replace(_ f: Fake, version: String) throws {
        try Data(Self.script(f.dir, version: version).utf8).write(to: f.vani, options: .atomic)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: f.vani.path)
    }

    /// The app's default turns the resident off: every request is one-shot, and a resident already running is stopped.
    func testTheOffSwitchForcesTheOneShot() throws {
        let suite = "dev.vbcr.vani.apply.tests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { UserDefaults().removePersistentDomain(forName: suite) }
        XCTAssertTrue(SimilarResident.isEnabled(defaults), "on by default")
        XCTAssertTrue(SimilarResident.isEnabled(nil))
        defaults.set("no", forKey: SimilarResident.defaultsKey)
        XCTAssertTrue(SimilarResident.isEnabled(defaults), "only a boolean false turns it off")

        let f = try fake()
        let settings = try tempDir(self)
        try DraftSettings(vaniStateDir: f.dir.appendingPathComponent("state").path).save(to: settings)
        SimilarResident.clearExiting()
        addTeardownBlock { SimilarResident.stopShared(); SimilarResident.clearExiting() }

        defaults.set(true, forKey: SimilarResident.defaultsKey)
        let on = DraftSettings.similar(loadingFrom: settings, vaniBinary: f.vani, resident: true, defaults: defaults).similar(r3)
        XCTAssertEqual(timing(on)?.via, .resident)
        let pid = try XCTUnwrap(f.pids.first)

        defaults.set(false, forKey: SimilarResident.defaultsKey)
        XCTAssertFalse(SimilarResident.isEnabled(defaults))
        let off = DraftSettings.similar(loadingFrom: settings, vaniBinary: f.vani, resident: true, defaults: defaults).similar(r3)
        XCTAssertEqual(off["available"] as? Bool, true)
        XCTAssertEqual(timing(off)?.via, .oneshot)
        XCTAssertEqual(f.oneshots.count, 1)
        XCTAssertTrue(gone(pid), "turning it off left the resident running")
        XCTAssertEqual(f.pids.count, 1, "no resident started while off")

        // The Chrome host's backend never keeps one, whatever the default says.
        defaults.set(true, forKey: SimilarResident.defaultsKey)
        let host = DraftSettings.similar(loadingFrom: settings, vaniBinary: f.vani, defaults: defaults).similar(r3)
        XCTAssertEqual(timing(host)?.via, .oneshot)
        XCTAssertEqual(f.pids.count, 1)
    }

    /// The agent's stop before it exits ends the shared resident (stdin closed, then signals) and starts none again;
    /// a resident dropped by its owner ends too.
    func testTheProcessEndsWithItsOwner() throws {
        let f = try fake()
        SimilarResident.clearExiting()
        defer { SimilarResident.clearExiting() }
        let shared = try XCTUnwrap(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: nil))
        XCTAssertTrue(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: nil) === shared, "one per binary and paths")
        let labels = SimilarLabels(vaniBinary: f.vani, timeout: SimilarOp.processSeconds, resident: shared)
        XCTAssertEqual(timing(labels.similar(r3))?.via, .resident)
        let pid = try XCTUnwrap(f.pids.first)
        SimilarResident.stopShared(exiting: true)
        XCTAssertTrue(gone(pid, within: 0.5), "the resident outlived the agent's stop")
        XCTAssertEqual(f.lines("eof"), ["eof"], "it was asked to exit by its stdin closing")
        XCTAssertNil(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: nil), "a resident started after the stop")

        // Asking for other paths stops the old shared one.
        SimilarResident.clearExiting()
        let a = try XCTUnwrap(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: "/tmp/a"))
        XCTAssertEqual(timing(SimilarLabels(vaniBinary: f.vani, resident: a).similar(r3))?.via, .resident)
        let aPid = try XCTUnwrap(f.pids.last)
        _ = SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: "/tmp/b")
        XCTAssertTrue(gone(aPid), "the resident for the old paths was left running")
        SimilarResident.stopShared()

        // A resident its owner drops ends with it.
        var owned: SimilarResident? = SimilarResident(binary: f.vani, configPath: nil, stateDir: nil)
        XCTAssertEqual(timing(SimilarLabels(vaniBinary: f.vani, resident: owned).similar(r3))?.via, .resident)
        let ownedPid = try XCTUnwrap(f.pids.last)
        owned = nil
        XCTAssertNil(owned)
        XCTAssertTrue(gone(ownedPid), "a dropped resident was left running")
    }

    /// stop() while a start waits for its hello: the started process is ended, never published, and the request fails.
    func testAStopDuringAStartEndsTheStartedProcess() throws {
        let f = try fake()
        try f.set("hello", "held")
        let res = resident(f)
        let request = r3
        let done = expectation(description: "the request")
        let outcome = OutcomeBox()
        Thread.detachNewThread {
            outcome.set(res.ask(request, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds))
            done.fulfill()
        }
        let end = Date().addingTimeInterval(5)
        while f.pids.isEmpty, Date() < end { Thread.sleep(forTimeInterval: 0.01) }
        let pid = try XCTUnwrap(f.pids.first, "the start did not spawn")
        res.stop() // while the hello is held
        try f.set("hellorelease", "go")
        wait(for: [done], timeout: 10)
        XCTAssertEqual(outcome.reason?.contains("stopped while it started"), true, "\(String(describing: outcome.reason))")
        XCTAssertNil(res.pid, "a process started before the stop was published after it")
        XCTAssertTrue(gone(pid), "the process started before the stop was left running")
    }

    /// The sweep during a start from a file that has since been replaced ends that start's process too.
    func testASweepDuringAStartFromAReplacedBinaryEndsIt() throws {
        let f = try fake()
        try f.set("hello", "held")
        let res = resident(f)
        let request = r3
        let done = expectation(description: "the request")
        let outcome = OutcomeBox()
        Thread.detachNewThread {
            outcome.set(res.ask(request, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds))
            done.fulfill()
        }
        let end = Date().addingTimeInterval(5)
        while f.pids.isEmpty, Date() < end { Thread.sleep(forTimeInterval: 0.01) }
        let pid = try XCTUnwrap(f.pids.first, "the start did not spawn")
        try replace(f, version: "2")
        res.stopIfReplaced() // while the hello is held
        try f.set("hellorelease", "go")
        wait(for: [done], timeout: 10)
        XCTAssertEqual(outcome.reason?.contains("stopped while it started"), true, "\(String(describing: outcome.reason))")
        XCTAssertNil(res.pid)
        XCTAssertTrue(gone(pid), "the process from the replaced binary was left running")
    }

    /// A stop() that lands after ask() took the request and before its start began is seen: the process started after
    /// it is ended, never published.
    func testAStopBeforeTheStartBeginsIsSeen() throws {
        let f = try fake()
        let res = resident(f)
        res.beforeStart = { [unowned res] in res.stop() }
        let outcome = res.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds)
        res.beforeStart = nil
        guard case .failed(let why) = outcome else { return XCTFail("a process started after a stop answered: \(outcome)") }
        XCTAssertTrue(why.contains("stopped while it started"), why)
        XCTAssertNil(res.pid, "a process started after the stop was published")
        let pid = try XCTUnwrap(f.pids.first)
        XCTAssertTrue(gone(pid), "the process started after the stop was left running")
        // The stop did not retire it: the next request starts afresh.
        guard case .answered = res.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds) else {
            return XCTFail("a plain stop retired the resident")
        }
        XCTAssertEqual(f.pids.count, 2)
    }

    /// A sweep that lands after ask() took the request and before its start began sees the pending start: when the file
    /// was replaced in that gap, the process started from it is ended, never published, and the next request starts afresh.
    func testASweepBeforeTheStartBeginsSeesThePendingStart() throws {
        let f = try fake()
        let res = resident(f)
        let swap = { [unowned self] in try self.replace(f, version: "2") }
        res.beforeStart = { [unowned res] in
            do { try swap() } catch { XCTFail("the binary was not replaced: \(error)") }
            res.stopIfReplaced()
        }
        let outcome = res.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds)
        res.beforeStart = nil
        guard case .failed(let why) = outcome else { return XCTFail("a start the sweep should have stopped answered: \(outcome)") }
        XCTAssertTrue(why.contains("stopped while it started"), why)
        XCTAssertNil(res.pid, "a process started across the sweep was published")
        let pid = try XCTUnwrap(f.pids.first)
        XCTAssertTrue(gone(pid), "the process started across the sweep was left running")
        guard case .answered = res.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds) else {
            return XCTFail("the request after the sweep did not start afresh")
        }
        XCTAssertEqual(f.pids.count, 2)
    }

    /// An ask() on a resident that stopShared has dropped, landing after the registry lock is released and before the
    /// stop, is refused as retired and starts nothing.
    func testAnAskInStopSharedsGapStartsNothing() throws {
        let f = try fake()
        SimilarResident.clearExiting()
        defer { SimilarResident.afterUnregister = nil; SimilarResident.stopShared(); SimilarResident.clearExiting() }
        let a = try XCTUnwrap(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: "/tmp/gap"))
        let request = r3
        let gap = OutcomeBox()
        SimilarResident.afterUnregister = {
            gap.set(a.ask(request, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + SimilarOp.processSeconds))
        }
        SimilarResident.stopShared()
        SimilarResident.afterUnregister = nil
        XCTAssertEqual(gap.reason?.contains("retired"), true, "an ask in the gap was not refused as retired: \(String(describing: gap.reason))")
        XCTAssertTrue(f.pids.isEmpty, "an ask in the gap started a process")
    }

    /// A resident the shared registry dropped (stopShared, or shared() for other paths) never starts a process again for
    /// a caller that still holds it; a resident only stopped does.
    func testARetiredResidentStartsNothing() throws {
        let f = try fake()
        SimilarResident.clearExiting()
        defer { SimilarResident.stopShared(); SimilarResident.clearExiting() }
        let deadline = { DispatchTime.now() + SimilarOp.processSeconds }

        let a = try XCTUnwrap(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: "/tmp/a"))
        guard case .answered = a.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: deadline()) else { return XCTFail("a did not answer") }
        let aPid = try XCTUnwrap(f.pids.last)
        SimilarResident.stopShared()
        guard case .failed(let why) = a.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: deadline()) else {
            return XCTFail("a resident dropped by stopShared answered")
        }
        XCTAssertTrue(why.contains("retired"), why)
        XCTAssertEqual(f.pids.count, 1, "a dropped resident started a process")
        XCTAssertTrue(gone(aPid))

        let b = try XCTUnwrap(SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: "/tmp/b"))
        guard case .answered = b.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: deadline()) else { return XCTFail("b did not answer") }
        let bPid = try XCTUnwrap(f.pids.last)
        _ = SimilarResident.shared(binary: f.vani, configPath: nil, stateDir: "/tmp/c")
        guard case .failed = b.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: deadline()) else {
            return XCTFail("a resident replaced in the registry answered")
        }
        XCTAssertEqual(f.pids.count, 2, "a replaced resident started a process")
        XCTAssertTrue(gone(bPid))
    }

    /// A newline-terminated line over maxLineBytes, read whole in one go, is never handed on as a line.
    func testAnOversizedCompleteLineIsNeverHandedOn() throws {
        let pipe = Pipe()
        let lines = SimilarResident.Lines()
        var payload = Data(#"{"id":"a","ok":true}"#.utf8) + Data([0x0A])
        payload.append(Data(repeating: UInt8(ascii: "x"), count: SimilarResident.maxLineBytes + 1))
        payload.append(0x0A)
        payload.append(Data(#"{"id":"b","ok":true}"#.utf8) + Data([0x0A]))
        let reader = pipe.fileHandleForReading
        let done = expectation(description: "the reader")
        Thread.detachNewThread {
            SimilarResident.read(reader.fileDescriptor, into: lines)
            done.fulfill()
        }
        XCTAssertTrue(JobsServeClient.writeAll(payload, to: pipe.fileHandleForWriting.fileDescriptor))
        try pipe.fileHandleForWriting.close()
        wait(for: [done], timeout: 10)
        guard case .line = lines.next(until: .now() + 1, id: "a") else { return XCTFail("the first line was lost") }
        switch lines.next(until: .now() + 1, id: "b") {
        case .tooLong: break
        case .line(let d): XCTFail("a line of \(d.count) bytes was handed on")
        case let other: XCTFail("\(other)")
        }
    }

    /// Turning the resident off stops one already running off the request's path: the request does not wait out the
    /// graces of a process that ignores its stdin closing and SIGTERM, and that process still ends.
    func testTheOffSwitchDoesNotHoldTheRequest() throws {
        let suite = "dev.vbcr.vani.apply.tests.\(UUID().uuidString)"
        let defaults = try XCTUnwrap(UserDefaults(suiteName: suite))
        addTeardownBlock { UserDefaults().removePersistentDomain(forName: suite) }
        let f = try fake()
        try f.set("hello", "stubborn")
        let settings = try tempDir(self)
        try DraftSettings(vaniStateDir: f.dir.appendingPathComponent("state").path).save(to: settings)
        SimilarResident.clearExiting()
        addTeardownBlock { SimilarResident.stopShared(); SimilarResident.clearExiting() }
        defaults.set(true, forKey: SimilarResident.defaultsKey)
        let on = DraftSettings.similar(loadingFrom: settings, vaniBinary: f.vani, resident: true, defaults: defaults).similar(r3)
        XCTAssertEqual(timing(on)?.via, .resident)
        let pid = try XCTUnwrap(f.pids.first)

        defaults.set(false, forKey: SimilarResident.defaultsKey)
        let started = Date()
        let backend = DraftSettings.similar(loadingFrom: settings, vaniBinary: f.vani, resident: true, defaults: defaults)
        XCTAssertLessThan(Date().timeIntervalSince(started), 0.75, "the off switch waited for the resident to stop")
        XCTAssertEqual(timing(backend.similar(r3))?.via, .oneshot)
        XCTAssertTrue(gone(pid, within: 10), "the resident was left running")
    }

    /// A start whose hello never comes fails by the hard limit, not two graces after it: the process, which ignores both
    /// its stdin closing and SIGTERM, is ended on a thread of its own, and is gone once the graces have run.
    func testAFailedStartReturnsByTheHardLimit() throws {
        let f = try fake()
        try f.set("hello", "mute")
        let res = resident(f)
        let limit = 0.8
        let started = Date()
        let outcome = res.ask(r3, vaniSeconds: SimilarOp.vaniSeconds, until: .now() + limit)
        let took = Date().timeIntervalSince(started)
        guard case .failed(let why) = outcome else { return XCTFail("a mute process answered: \(outcome)") }
        XCTAssertTrue(why.contains("did not say hello by the hard limit"), why)
        XCTAssertLessThan(took, limit + 0.4, "the failed start held the caller past its hard limit")
        XCTAssertNil(res.pid)
        let pid = try XCTUnwrap(f.pids.first)
        XCTAssertTrue(gone(pid, within: 3 * VaniProcess.terminationGrace + 2), "the failed start's process was left running")
    }

    /// The hello this client accepts, and the ones it does not.
    func testHelloProblems() {
        func line(_ s: String) -> Data { Data(s.utf8) }
        XCTAssertNil(SimilarResident.helloProblem(line(#"{"id":"hello","ok":true,"result":{"protocol":1,"ops":["hello","similar"]}}"#)))
        for bad in [#"{"id":"hello","ok":true,"result":{"protocol":2,"ops":["similar"]}}"#,
                    #"{"id":"hello","ok":true,"result":{"protocol":1,"ops":["hello"]}}"#,
                    #"{"id":"hello","ok":false,"error":{"code":"E_BAD_REQUEST","message":"x"}}"#,
                    #"{"id":"hello","ok":true,"result":{"protocol":"1","ops":["similar"]}}"#,
                    "not json", ""] {
            XCTAssertNotNil(SimilarResident.helloProblem(line(bad)), bad)
        }
    }
}

private final class OutcomeBox: @unchecked Sendable {
    private let lock = NSLock()
    private var outcome: SimilarResident.Outcome?
    func set(_ o: SimilarResident.Outcome) { lock.lock(); outcome = o; lock.unlock() }
    /// The failure's reason, or nil when it answered (or has not returned).
    var reason: String? {
        lock.lock()
        defer { lock.unlock() }
        if case .failed(let why) = outcome { return why }
        return nil
    }
}

private final class ReplyBox: @unchecked Sendable {
    private let lock = NSLock()
    private var reply: [String: Any] = [:]
    func set(_ r: [String: Any]) { lock.lock(); reply = r; lock.unlock() }
    var value: [String: Any] { lock.lock(); defer { lock.unlock() }; return reply }
}
