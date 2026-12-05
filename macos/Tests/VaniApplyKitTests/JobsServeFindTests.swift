import Foundation
import XCTest
@testable import VaniApplyKit

/// The browser's page lookup (`jobs find`) through a resident `vani jobs serve`, against a fake vani: a
/// serve that offers find or not, one that is still starting, dies, or is busy; the read-your-writes flag
/// after an ingest; and the serve's end.
final class JobsServeFindTests: XCTestCase {
    static let page = "https://boards.greenhouse.io/acme/jobs/1"
    static let found = #"{"url":"https://boards.greenhouse.io/acme/jobs/1","matches":1,"job":{"key":"gh:acme:1","company":"Acme","title":"Inference Engineer","status":"digested","matched_on":"url"},"ledger":"/state/ledger","records":12}"#

    /// What the fake's serve does with a find request.
    enum OnFind: String {
        case reply, die, busy, busyOnce, refuseFresh, failFresh
        /// Answers each find after 2 s, reading nothing meanwhile.
        case slow
    }

    /// A fake vani in a directory of its own. As `jobs serve` it appends its state folder to `starts` and its pid to `pids`,
    /// waits `helloDelay` seconds before it reads anything (or exits then, with `dieBeforeHello`), says
    /// hello offering `ops`, appends every request line to `requests`, answers finds as `onFind` says,
    /// (with `stallAfterHello` it then never reads again: it becomes `sleep 30`, same pid),
    /// and appends "eof" to `eof` when its stdin ends (with `ignoreEOF` it then waits on, and with
    /// `ignoreTERM` it ignores SIGTERM too). As a command it appends its arguments to `ran` and prints a find reply, or for an
    /// ingest reads its stdin and exits `ingestStatus`.
    struct Fake {
        let dir: URL
        var vani: URL { dir.appendingPathComponent("vani") }
        func lines(_ name: String) -> [String] {
            guard let s = try? String(contentsOf: dir.appendingPathComponent(name), encoding: .utf8) else { return [] }
            return s.split(separator: "\n").map(String.init)
        }
        var ran: [String] { lines("ran") }
        /// The state folder each serve was started with ("" for none).
        var starts: [String] { lines("starts").map { String($0.dropFirst(2)) } }
        var requests: [String] { lines("requests") }
        var finds: [String] { requests.filter { $0.contains(#""op":"find""#) } }
        var eofs: Int { lines("eof").count }
        /// The pid of each serve started.
        var pids: [Int32] { lines("pids").compactMap { Int32($0) } }
    }

    func fake(ops: [String] = ["find", "gaps", "hello", "list", "show", "stats"], onFind: OnFind = .reply,
              helloDelay: Double = 0, dieBeforeHello: Bool = false, ignoreEOF: Bool = false,
              ignoreTERM: Bool = false, stallAfterHello: Bool = false, ingestStatus: Int32 = 0) throws -> Fake {
        let dir = try tempDir(self)
        let list = ops.map { "\"\($0)\"" }.joined(separator: ",")
        let reply = #"printf '{"id":"%s","ok":true,"result":%s}\n' "$id" '\#(Self.found)'"#
        let busy = #"printf '{"id":"%s","ok":false,"error":{"code":"E_BUSY","message":"4 requests are already running","retryable":true}}\n' "$id""#
        let bad = #"printf '{"id":"%s","ok":false,"error":{"code":"E_BAD_REQUEST","message":"fake"}}\n' "$id""#
        let failed = #"printf '{"id":"%s","ok":false,"error":{"code":"E_COMMAND","message":"jobs find: read the ledger: fake"}}\n' "$id""#
        let onFindScript: String
        switch onFind {
        case .reply: onFindScript = reply
        case .die: onFindScript = "exit 1"
        case .busy: onFindScript = busy
        case .busyOnce: onFindScript = "if [ $n = 1 ]; then \(busy); else \(reply); fi"
        case .refuseFresh: onFindScript = "case \"$line\" in *--fresh*) \(bad) ;; *) \(reply) ;; esac"
        case .failFresh: onFindScript = "case \"$line\" in *--fresh*) \(failed) ;; *) \(reply) ;; esac"
        case .slow: onFindScript = "/bin/sleep 2; \(reply)"
        }
        let script = #"""
        #!/bin/sh
        d='\#(dir.path)'
        if [ "$2" = serve ]; then
          printf 's:%s\n' "$VANI_STATE_DIR" >> "$d/starts"
          echo $$ >> "$d/pids"
          /bin/sleep \#(helloDelay)
          [ \#(dieBeforeHello ? 1 : 0) = 1 ] && exit 1
          n=0
          while IFS= read -r line; do
            printf '%s\n' "$line" >> "$d/requests"
            id=$(printf '%s' "$line" | /usr/bin/sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
            case "$line" in
              *'"op":"hello"'*) printf '{"id":"%s","ok":true,"result":{"protocol":1,"ops":[\#(list)]}}\n' "$id"
                [ \#(stallAfterHello ? 1 : 0) = 1 ] && exec /bin/sleep 30 ;;
              *'"op":"find"'*) n=$((n+1)); \#(onFindScript) ;;
              *) \#(bad) ;;
            esac
          done
          echo eof >> "$d/eof"
          if [ \#(ignoreEOF ? 1 : 0) = 1 ]; then
            [ \#(ignoreTERM ? 1 : 0) = 1 ] && trap '' TERM
            while :; do /bin/sleep 0.1; done
          fi
          exit 0
        fi
        printf '%s\n' "$*" >> "$d/ran"
        case "$2" in
          find) printf '%s\n' '\#(Self.found)' ;;
          ingest) cat > /dev/null; printf '%s\n' '{"queued":1}'; exit \#(ingestStatus) ;;
        esac
        exit 0
        """#
        try Data(script.utf8).write(to: dir.appendingPathComponent("vani"))
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: dir.appendingPathComponent("vani").path)
        return Fake(dir: dir)
    }

    /// A serve client for `f`, stopped when the test ends.
    func serve(_ f: Fake) -> JobsServeClient {
        let s = JobsServeClient(binary: f.vani, configPath: nil, stateDir: nil)
        addTeardownBlock { s.stop() }
        return s
    }

    /// Polls `condition` up to `seconds`.
    func eventually(_ seconds: Double = 10, _ condition: () -> Bool) -> Bool {
        let deadline = Date().addingTimeInterval(seconds)
        while !condition() {
            if Date() >= deadline { return false }
            Thread.sleep(forTimeInterval: 0.02)
        }
        return true
    }

    // MARK: find through serve

    /// A serve whose hello offers find answers it; the command never runs.
    func testFindGoesToAServeThatOffersIt() throws {
        let f = try fake()
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertEqual(f.ran, [], "the command ran beside serve")
        XCTAssertEqual(f.finds.count, 2)
        XCTAssertEqual(s.answered, 2)
        XCTAssertFalse(f.finds.contains { $0.contains("--fresh") }, "no ingest ran, so no find asks for a fresh view")
    }

    /// A serve from before find (its hello does not offer it) stays in use for the views, and a find
    /// runs the command.
    func testFindRunsTheCommandWhenServeDoesNotOfferIt() throws {
        let f = try fake(ops: ["gaps", "hello", "list", "show", "stats"])
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        _ = try s.ask(op: "list", args: [], timeout: 1) // starts serve
        XCTAssertTrue(eventually { s.isReady })
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertEqual(f.ran, ["jobs find --json --url \(Self.page)"])
        XCTAssertEqual(f.finds, [], "serve was asked an op it does not offer")
        XCTAssertNil(s.unavailable, "a serve without find is not disabled")
    }

    /// A find that arrives while serve is starting waits for its hello and asks it: no second vani
    /// starts beside it, however many finds arrive at once.
    func testColdStartWaitsForServeInsteadOfRunningTheCommand() throws {
        let f = try fake(helloDelay: 1)
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        let started = Date()
        let keys = Locked<[String?]>([])
        DispatchQueue.concurrentPerform(iterations: 3) { _ in
            let key = (try? c.find(url: Self.page))?.job?.key
            keys.mutate { $0.append(key) }
        }
        XCTAssertEqual(keys.value, ["gh:acme:1", "gh:acme:1", "gh:acme:1"])
        XCTAssertGreaterThanOrEqual(Date().timeIntervalSince(started), 0.9, "answered before serve said hello")
        XCTAssertEqual(f.ran, [], "a command ran beside the starting serve")
        XCTAssertEqual(f.starts.count, 1, "one serve")
        XCTAssertEqual(f.finds.count, 3)
    }

    /// The page checks run before anything starts: a hostile URL starts neither serve nor the command.
    func testHostileURLsStartNothingThroughTheResidentBackend() throws {
        let f = try fake()
        let s = serve(f)
        let ops = AgentJobsOps(jobs: JobsClient(vaniBinary: f.vani, timeout: 4, serve: s))
        for url in ["", "javascript:alert(1)", "https://x.example/a b", "https://x.example/" + String(repeating: "a", count: 3000),
                    "-https://x.example/a", "https://x.example/<script>", "file:///etc/passwd"] {
            XCTAssertNotNil(ops.find(url: url).error, url)
        }
        XCTAssertEqual(f.starts, [], "serve was started for a refused URL")
        XCTAssertEqual(f.ran, [])
        XCTAssertNotNil(ops.find(url: Self.page).match)
    }
    /// The time runs out while serve is still starting: the find fails as the command's timeout does,
    /// within its budget, and no command starts.
    func testColdStartWaitRunsOut() throws {
        let f = try fake(helloDelay: 5)
        let c = JobsClient(vaniBinary: f.vani, timeout: 1.5, serve: serve(f))
        let started = Date()
        XCTAssertThrowsError(try c.find(url: Self.page)) {
            XCTAssertEqual(($0 as? BankError)?.description, "vani jobs find did not finish within 1 s")
        }
        // Under the 5 s hello by a margin a saturated machine keeps: the find did not wait for serve.
        XCTAssertLessThan(Date().timeIntervalSince(started), 4)
        XCTAssertEqual(f.ran, [], "a command ran beside the starting serve")
        XCTAssertEqual(f.finds, [], "serve was asked before its hello")
        XCTAssertEqual(f.starts.count, 1)
    }

    /// A serve that ends before its hello is not waited on: with time left the command answers; with
    /// less than findCommandReserve left the find fails without starting it.
    func testServeThatDiesWhileStartingFallsBackOnlyWithTimeLeft() throws {
        let early = try fake(helloDelay: 0.2, dieBeforeHello: true)
        let c = JobsClient(vaniBinary: early.vani, timeout: 4, serve: serve(early))
        let started = Date()
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertLessThan(Date().timeIntervalSince(started), 3.5, "waited past serve's death")
        XCTAssertEqual(early.ran, ["jobs find --json --url \(Self.page)"])
        XCTAssertEqual(early.starts.count, 1, "a second serve started")

        let late = try fake(helloDelay: 2.8, dieBeforeHello: true)
        let d = JobsClient(vaniBinary: late.vani, timeout: 4, serve: serve(late))
        XCTAssertThrowsError(try d.find(url: Self.page)) {
            XCTAssertEqual(($0 as? BankError)?.description, "vani jobs find did not finish within 4 s")
        }
        XCTAssertEqual(late.ran, [], "the command started with too little time left to answer")
    }

    /// A serve that dies with the find open: the command answers in the time left.
    func testServeDiesMidFind() throws {
        let f = try fake(onFind: .die)
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertEqual(f.finds.count, 1)
        XCTAssertEqual(f.ran, ["jobs find --json --url \(Self.page)"])
        XCTAssertEqual(s.answered, 0)
    }

    /// E_BUSY is asked once more after a pause; busy again, the command answers. Never a loop.
    func testBusyServeIsAskedOnceMore() throws {
        let once = try fake(onFind: .busyOnce)
        let c = JobsClient(vaniBinary: once.vani, timeout: 4, serve: serve(once))
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertEqual(once.finds.count, 2)
        XCTAssertEqual(once.ran, [])

        let always = try fake(onFind: .busy)
        let d = JobsClient(vaniBinary: always.vani, timeout: 4, serve: serve(always))
        XCTAssertEqual(try d.find(url: Self.page).job?.key, "gh:acme:1")
        XCTAssertEqual(always.finds.count, 2, "busy was asked more than twice")
        XCTAssertEqual(always.ran, ["jobs find --json --url \(Self.page)"])
    }

    /// Serves that die before hello: two starts, then every find runs the command and serve is
    /// not started again.
    func testServeIsStartedAtMostTwice() throws {
        let f = try fake(helloDelay: 0.1, dieBeforeHello: true)
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        for _ in 0..<3 {
            XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
            Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
        }
        XCTAssertEqual(f.starts.count, JobsServeClient.maxStarts)
        XCTAssertEqual(f.ran.count, 3)
        XCTAssertNotNil(s.unavailable)
    }

    /// The app's views keep their behaviour: while serve starts, ask does not wait (the command answers).
    func testAskStillDoesNotWaitForAStartingServe() throws {
        let f = try fake(helloDelay: 10)
        let s = serve(f)
        let started = Date()
        XCTAssertNil(try s.ask(op: "list", args: [], timeout: 8))
        // Well under the 10 s hello and the 8 s timeout: ask did not wait for either.
        XCTAssertLessThan(Date().timeIntervalSince(started), 5)
        XCTAssertFalse(s.isReady)
        XCTAssertTrue(eventually { f.starts.count == 1 }, "ask began no start")
        XCTAssertNil(try s.ask(op: "list", args: [], timeout: 4), "a second ask while serve starts")
        XCTAssertEqual(f.starts.count, 1)
    }

    // MARK: read-your-writes

    /// After an ingest (it may have written, whatever it answered) the next serve find carries
    /// --fresh, and only that one; two ingests before a find need one fresh find.
    func testFindAfterAnIngestAsksForAFreshView() throws {
        for status: Int32 in [0, 1] {
            let f = try fake(ingestStatus: status)
            let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: serve(f))
            _ = try c.find(url: Self.page)
            _ = try? c.ingest(payload: Data("{}".utf8))
            _ = try c.find(url: Self.page)
            _ = try c.find(url: Self.page)
            _ = try? c.ingest(payload: Data("{}".utf8))
            _ = try? c.ingest(payload: Data("{}".utf8))
            _ = try c.find(url: Self.page)
            _ = try c.find(url: Self.page)
            XCTAssertEqual(f.finds.map { $0.contains("\"--fresh\"") }, [false, true, false, true, false], "ingest exit \(status)")
            XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs ingest") }.count, 3, "ingest runs the command")
            XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs find") }, [])
        }
    }

    /// A find the command answers after an ingest is not given --fresh; the next serve find still is.
    func testTheCommandNeverGetsFreshAndTheFlagWaitsForServe() throws {
        let f = try fake(onFind: .busy)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: serve(f))
        _ = try c.ingest(payload: Data("{}".utf8))
        _ = try c.find(url: Self.page)
        XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs find") }, ["jobs find --json --url \(Self.page)"])
        XCTAssertEqual(f.finds.count, 2)
        XCTAssertTrue(f.finds.allSatisfy { $0.contains("\"--fresh\"") })
    }

    /// A find serve refuses (E_BAD_REQUEST: here its --fresh) is the answer: the caller sees serve's
    /// error, never "no match", and the command, which would refuse the same arguments, never runs.
    func testAFindServeRefusesIsAnErrorAndRunsNoCommand() throws {
        let f = try fake(onFind: .refuseFresh)
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        XCTAssertEqual(try c.find(url: Self.page).job?.key, "gh:acme:1")
        _ = try c.ingest(payload: Data("{}".utf8))
        for _ in 0..<3 {
            XCTAssertThrowsError(try c.find(url: Self.page)) {
                XCTAssertEqual(($0 as? BankError)?.description, "fake")
            }
        }
        XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs find") }, [], "the command ran for a find serve refused")
        XCTAssertEqual(f.finds.count, 4)
        let ops = AgentJobsOps(jobs: c)
        XCTAssertNil(ops.find(url: Self.page).match)
        XCTAssertEqual(ops.find(url: Self.page).error, "fake")
    }

    /// A fresh find the command failed inside serve is thrown as the command's failure, and the next
    /// find is asked fresh again: a failure covers no write.
    func testAFailedFreshFindLeavesTheNextOneFresh() throws {
        let f = try fake(onFind: .failFresh)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: serve(f))
        _ = try c.ingest(payload: Data("{}".utf8))
        XCTAssertThrowsError(try c.find(url: Self.page)) {
            XCTAssertEqual(($0 as? BankError)?.description, "jobs find: read the ledger: fake")
        }
        XCTAssertThrowsError(try c.find(url: Self.page))
        XCTAssertEqual(f.finds.map { $0.contains("\"--fresh\"") }, [true, true])
        XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs find") }, [], "a failure serve reported ran the command again")
    }

    // MARK: the agent

    /// The agent's backends, over settings saved in a folder of the test's and the shared serve.
    func agent(_ f: Fake, state: String) throws -> (AgentJobsBackends, URL) {
        let settings = try tempDir(self)
        try DraftSettings(vaniStateDir: state).save(to: settings)
        addTeardownBlock {
            JobsServeClient.stopShared()
            JobsServeClient.clearExiting()
        }
        return (AgentJobsBackends(storeDir: settings, vaniBinary: f.vani), settings)
    }

    /// The agent's find goes to serve; an agent ingest runs the command and makes the next find fresh;
    /// a mark runs the command.
    func testAgentFindIsResidentAndIngestMakesItFresh() throws {
        let f = try fake()
        let (a, _) = try agent(f, state: try tempDir(self).path)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        // A request the agent refuses runs nothing, so nothing was written.
        XCTAssertNotNil(a.ingest.ingest(payload: Data(#"{"jobs":[]}"#.utf8)).error)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        let batch = #"{"page":{"url":"https://x.example/jobs"},"jobs":[{"title":"Engineer","url":"https://x.example/jobs/1"}]}"#
        XCTAssertNil(a.ingest.ingest(payload: Data(batch.utf8)).error)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs ingest") }, ["jobs ingest --json"])
        XCTAssertEqual(f.finds.map { $0.contains("\"--fresh\"") }, [false, false, true, false])
        XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs find") }, [])
        XCTAssertEqual(f.starts.count, 1)
        _ = a.markApplied.markApplied(key: "gh:acme:1")
        XCTAssertTrue(f.ran.contains("jobs mark --json gh:acme:1 applied"), "\(f.ran)")
    }

    /// Settings re-read per call: a find after the state folder changed asks a serve for the new one,
    /// and the old serve is asked to exit.
    func testAgentSettingsChangedBetweenFinds() throws {
        let f = try fake()
        let one = try tempDir(self).path, two = try tempDir(self).path
        let (a, settings) = try agent(f, state: one)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        try DraftSettings(vaniStateDir: two).save(to: settings)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertEqual(f.starts, [one, two])
        XCTAssertTrue(eventually { f.eofs == 1 }, "the old serve was not asked to exit")
        XCTAssertEqual(f.ran, [])
    }

    /// warm begins serve without waiting for it, so a find then meets it loading; unreadable
    /// settings start nothing.
    func testAgentWarmStartsServeWithoutBlocking() throws {
        let f = try fake(helloDelay: 2)
        let (a, _) = try agent(f, state: try tempDir(self).path)
        a.warm()
        // Had warm waited for serve, serve would have read its hello by now.
        XCTAssertEqual(f.requests, [], "warm waited for serve's hello")
        XCTAssertTrue(eventually { f.starts.count == 1 })
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertEqual(f.starts.count, 1)
        XCTAssertEqual(f.ran, [])

        let g = try fake()
        let bad = try tempDir(self)
        try Data("not json".utf8).write(to: bad.appendingPathComponent("draft-settings.json"))
        AgentJobsBackends(storeDir: bad, vaniBinary: g.vani).warm()
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(g.starts, [])
        XCTAssertNotNil(AgentJobsBackends(storeDir: bad, vaniBinary: g.vani).find.find(url: Self.page).error)
        XCTAssertEqual(g.starts, [])
        XCTAssertEqual(g.ran, [])
    }

    /// In the agent, a serve whose hello does not offer find (an older vani) is of no use: it is
    /// stopped at its hello and not started again; finds run the command.
    func testAgentStopsAServeThatDoesNotOfferFind() throws {
        let f = try fake(ops: ["gaps", "hello", "list", "show", "stats"])
        let (a, _) = try agent(f, state: try tempDir(self).path)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertEqual(f.starts.count, 1)
        let pid = try XCTUnwrap(f.pids.first)
        XCTAssertTrue(eventually { kill(pid, 0) == -1 }, "the serve without find was left running")
        Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
        a.warm()
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(f.starts.count, 1, "the serve without find was started again")
        XCTAssertEqual(f.ran.filter { $0.hasPrefix("jobs find") }.count, 3)
        XCTAssertEqual(f.finds, [])
    }

    /// warm starts serve once per agent: after that serve dies, a later warm does not start it again
    /// (a find still may, within maxStarts).
    func testAgentWarmsOnce() throws {
        let f = try fake(helloDelay: 0.1, dieBeforeHello: true)
        let (a, _) = try agent(f, state: try tempDir(self).path)
        a.warm()
        XCTAssertTrue(eventually { f.starts.count == 1 })
        Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.5)
        a.warm()
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(f.starts.count, 1, "a second warm started serve again")
    }

    /// Once the agent has begun stopping serve to exit, a find in that window starts no serve.
    func testNoServeStartsOnceTheAgentIsStopping() throws {
        let f = try fake()
        let (a, _) = try agent(f, state: try tempDir(self).path)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        XCTAssertTrue(AgentJobsBackends.stopServe())
        _ = a.find.find(url: Self.page)
        a.warm()
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(f.starts.count, 1, "a serve started while the agent was exiting")
    }

    /// A client handed out before the agent began stopping serve to exit, that reaches its find after
    /// the old serve was stopped, starts no serve: nothing would stop it.
    func testAClientIssuedBeforeTheAgentStopsStartsNoServeAfter() throws {
        let f = try fake()
        let state = try tempDir(self).path
        _ = try agent(f, state: state)
        let held = JobsServeClient.shared(binary: f.vani, configPath: nil, stateDir: state, findOnly: true)
        XCTAssertNotNil(try held.find(args: ["--url", Self.page], timeout: 4))
        XCTAssertTrue(AgentJobsBackends.stopServe())
        XCTAssertNil(try held.find(args: ["--url", Self.page], timeout: 4), "the stopped client asked a serve")
        held.start()
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(f.starts.count, 1, "a client issued before the stop started a serve after it")
        XCTAssertNotNil(held.unavailable)
    }

    /// A warm-up holding settings read before a change does not stop the serve a request already
    /// started for the new settings, and starts none for the old ones.
    func testAStaleWarmUpDoesNotReplaceTheCurrentServe() throws {
        let f = try fake()
        let old = try tempDir(self).path, new = try tempDir(self).path
        let (a, _) = try agent(f, state: old) // the settings the warm-up reads: the old ones
        let current = JobsServeClient.shared(binary: f.vani, configPath: nil, stateDir: new, findOnly: true)
        XCTAssertNotNil(try current.find(args: ["--url", Self.page], timeout: 4))
        let pid = try XCTUnwrap(current.pid)
        a.warm()
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(f.starts, [new], "the stale warm-up started a serve for the old settings")
        XCTAssertEqual(f.eofs, 0, "the stale warm-up stopped the current serve")
        XCTAssertEqual(current.pid, pid)
        XCTAssertNil(current.unavailable)
        XCTAssertNotNil(try current.find(args: ["--url", Self.page], timeout: 4))

        // With no serve current, the warm-up starts the one its settings name.
        XCTAssertTrue(JobsServeClient.stopShared())
        let (b, _) = try agent(f, state: old)
        b.warm()
        XCTAssertTrue(eventually { f.starts == [new, old] })
    }

    /// A client that `shared` replaced (other settings) is stopped for good: one a caller still holds,
    /// or a warm-up picked before the replacement, starts no serve that nothing would track.
    func testAReplacedClientStartsNoServe() throws {
        let f = try fake()
        let one = try tempDir(self).path, two = try tempDir(self).path
        _ = try agent(f, state: one) // the teardown stops the shared serve
        let old = JobsServeClient.shared(binary: f.vani, configPath: nil, stateDir: one, findOnly: true)
        XCTAssertNotNil(try old.find(args: ["--url", Self.page], timeout: 4))
        let new = JobsServeClient.shared(binary: f.vani, configPath: nil, stateDir: two, findOnly: true)
        old.start()
        XCTAssertNil(try old.find(args: ["--url", Self.page], timeout: 4), "the replaced client asked a serve")
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(f.starts, [one], "the replaced client started a serve nothing tracks")
        XCTAssertNotNil(old.unavailable)
        XCTAssertNotNil(try new.find(args: ["--url", Self.page], timeout: 4))
        XCTAssertEqual(f.starts, [one, two])
    }

    /// A find whose request cannot be written (serve stopped reading and its stdin is full) ends by its
    /// deadline, as does one queued behind that write: serve is taken as hung and terminated, and
    /// later finds follow the rules for a serve that died.
    func testAFindAgainstAServeThatStoppedReadingEndsByItsDeadline() throws {
        let f = try fake(stallAfterHello: true)
        let s = serve(f)
        s.start()
        XCTAssertTrue(eventually { s.isReady })
        let pid = try XCTUnwrap(s.pid)
        let big = String(repeating: "a", count: 1 << 20) // far past a pipe's buffer
        let margin = 1.0
        let first = Locked<(Double, String)?>(nil), second = Locked<(Double, String)?>(nil)
        let done = DispatchGroup()
        func run(_ args: [String], _ timeout: Double, into box: Locked<(Double, String)?>) {
            done.enter()
            DispatchQueue.global().async {
                let t = Date()
                var outcome: String
                do { outcome = "returned \(String(describing: try s.find(args: args, timeout: timeout)))" } catch { outcome = "\(error)" }
                box.mutate { $0 = (Date().timeIntervalSince(t), outcome) }
                done.leave()
            }
        }
        run(["--url", big], 2, into: first)
        Thread.sleep(forTimeInterval: 0.3) // the first write fills the pipe and blocks
        run(["--url", Self.page], 0.5, into: second) // waits behind that write
        XCTAssertEqual(done.wait(timeout: .now() + 2 + margin + 1), .success, "a find outlived its deadline")
        let (t1, o1) = try XCTUnwrap(first.value), (t2, o2) = try XCTUnwrap(second.value)
        XCTAssertLessThanOrEqual(t1, 2 + margin, o1)
        XCTAssertLessThanOrEqual(t2, 0.5 + margin, o2)
        XCTAssertTrue(o1.contains("did not finish within 2 s"), o1)
        XCTAssertTrue(o2.contains("did not finish within 0 s"), o2)
        XCTAssertTrue(eventually(5) { kill(pid, 0) == -1 }, "the serve that stopped reading was left running")
        // As after a death: within the backoff a find runs the command; after it, serve starts again.
        XCTAssertNil(try s.find(args: ["--url", Self.page], timeout: 1))
        XCTAssertEqual(f.starts.count, 1)
        Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
        _ = try? s.find(args: ["--url", Self.page], timeout: 0.5)
        XCTAssertEqual(f.starts.count, 2)
    }

    /// A serve that is slow to answer but still reads its stdin is not taken as hung: a find that
    /// runs out of time is a timeout, as before, and the same serve answers the next one.
    func testASlowServeThatStillReadsIsNotStopped() throws {
        let f = try fake(onFind: .slow)
        let s = serve(f)
        s.start()
        XCTAssertTrue(eventually { s.isReady })
        let pid = try XCTUnwrap(s.pid)
        XCTAssertThrowsError(try s.find(args: ["--url", Self.page], timeout: 0.5)) { error in
            XCTAssertTrue("\(error)".contains("did not finish within"), "\(error)")
        }
        XCTAssertNotNil(try s.find(args: ["--url", Self.page], timeout: 6))
        XCTAssertEqual(s.pid, pid, "the slow serve was stopped")
        XCTAssertEqual(f.starts.count, 1)
        XCTAssertNil(s.unavailable)
    }

    // MARK: the serve's end

    /// A request whose write is blocked on the stdin of a serve that stopped reading does not hold up a
    /// stop: stopAndWait and stop end that serve within their bounds, and the blocked request is released.
    func testStopIsBoundedWhileAWriteIsBlockedOnAServeThatStoppedReading() throws {
        let big = String(repeating: "a", count: 1 << 20) // far past a pipe's buffer, under maxRequestBytes
        for waits in [true, false] {
            let f = try fake(stallAfterHello: true)
            let s = serve(f)
            s.start()
            XCTAssertTrue(eventually { s.isReady })
            let pid = try XCTUnwrap(s.pid)
            let released = DispatchSemaphore(value: 0)
            DispatchQueue.global().async {
                _ = try? s.find(args: ["--url", big], timeout: 60)
                released.signal()
            }
            Thread.sleep(forTimeInterval: 0.5) // the write fills the pipe and blocks
            XCTAssertEqual(released.wait(timeout: .now()), .timedOut, "the write did not block")
            let stopped = DispatchSemaphore(value: 0)
            let started = Date()
            DispatchQueue.global().async {
                if waits { _ = s.stopAndWait(grace: 0.3) } else { s.stop() }
                stopped.signal()
            }
            XCTAssertEqual(stopped.wait(timeout: .now() + 5), .success, "the stop (waits: \(waits)) hung behind a blocked write")
            XCTAssertLessThanOrEqual(Date().timeIntervalSince(started), 2, "past the stop's bound")
            XCTAssertTrue(eventually(5) { kill(pid, 0) == -1 }, "the serve outlived the stop (waits: \(waits))")
            XCTAssertEqual(released.wait(timeout: .now() + 5), .success, "the blocked request was not released")
        }
    }

    /// What the agent runs before it exits: serve's stdin is closed and serve exits on its own, even
    /// with another child of this process (a one-shot vani) alive that could have inherited the pipe.
    func testStopServeEndsTheChildThroughItsStdin() throws {
        let f = try fake()
        let (a, _) = try agent(f, state: try tempDir(self).path)
        XCTAssertNotNil(a.find.find(url: Self.page).match)
        let pid = try XCTUnwrap(f.pids.first)
        let sibling = Process()
        sibling.executableURL = URL(fileURLWithPath: "/bin/sleep")
        sibling.arguments = ["10"]
        try sibling.run()
        defer { sibling.terminate() }
        XCTAssertTrue(AgentJobsBackends.stopServe())
        // The fake writes "eof" only when its stdin ends; a SIGTERM would have ended it inside read.
        XCTAssertEqual(f.eofs, 1, "serve was signalled, not asked")
        XCTAssertEqual(kill(pid, 0), -1, "serve outlived the stop")
        XCTAssertTrue(sibling.isRunning)
    }

    /// A serve that ignores its closed stdin is terminated; stopAndWait returns once it is gone.
    func testStopAndWaitTerminatesAServeThatIgnoresItsStdin() throws {
        let f = try fake(ignoreEOF: true)
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        _ = try c.find(url: Self.page)
        let pid = try XCTUnwrap(s.pid)
        XCTAssertTrue(s.stopAndWait(grace: 0.3))
        XCTAssertEqual(f.eofs, 1)
        XCTAssertEqual(kill(pid, 0), -1, "serve outlived stopAndWait")
        XCTAssertTrue(s.stopAndWait(grace: 0.3), "nothing left to stop")
    }

    /// A serve that ignores SIGTERM too is not sent SIGKILL (its pid may no longer be its own by then):
    /// stopAndWait gives up within its bound and says so. The test ends the child it started.
    func testStopAndWaitSendsNoKillAndReportsAServeThatOutlivedIt() throws {
        let f = try fake(ignoreEOF: true, ignoreTERM: true)
        let s = serve(f)
        let c = JobsClient(vaniBinary: f.vani, timeout: 4, serve: s)
        _ = try c.find(url: Self.page)
        let pid = try XCTUnwrap(s.pid)
        defer { kill(pid, SIGKILL) }
        XCTAssertFalse(s.stopAndWait(grace: 0.3), "a serve still running was reported gone")
        XCTAssertEqual(kill(pid, 0), 0, "serve was killed")
    }
}

/// A value shared between threads of a test.
final class Locked<T>: @unchecked Sendable {
    private let lock = NSLock()
    private var v: T
    init(_ v: T) { self.v = v }
    var value: T { lock.lock(); defer { lock.unlock() }; return v }
    func mutate(_ body: (inout T) -> Void) { lock.lock(); body(&v); lock.unlock() }
}
