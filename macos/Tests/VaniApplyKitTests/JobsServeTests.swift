import XCTest
@testable import VaniApplyKit

final class JobsServeTests: XCTestCase {
    // MARK: reading response lines

    func testLineIDAndOKResult() {
        let line = Data(#"{"id":"12","ok":true,"result":{"view":"new","jobs":[{"title":"a > b"}]}}"#.utf8)
        XCTAssertEqual(JobsServeClient.lineID(line), "12")
        XCTAssertEqual(JobsServeClient.okResult(line, id: "12").map { String(decoding: $0, as: UTF8.self) },
                       #"{"view":"new","jobs":[{"title":"a > b"}]}"#, "the result bytes, unparsed")
        XCTAssertNil(JobsServeClient.okResult(line, id: "1"), "another id is not this request's result")
        XCTAssertNil(JobsServeClient.okResult(Data(#"{"id":"12","ok":false,"error":{}}"#.utf8), id: "12"))
        XCTAssertNil(JobsServeClient.okResult(Data(#"{"id":"12","ok":true,"result":"#.utf8), id: "12"), "a cut line")
        for bad in ["", "not json", #"{"op":"x"}"#, #"{"id":12}"#, #"{"id":""# + String(repeating: "9", count: 40) + #""}"#] {
            XCTAssertNil(JobsServeClient.lineID(Data(bad.utf8)), bad)
        }
    }

    func testAnswerMapsServeErrors() throws {
        func line(_ code: String) -> Data {
            Data(#"{"id":"7","ok":false,"error":{"code":"\#(code)","message":"why","retryable":true}}"#.utf8)
        }
        XCTAssertEqual(try JobsServeClient.answer(line("E_COMMAND"), id: "7", name: "vani jobs show", timeout: 30), .failed(message: "why"))
        XCTAssertThrowsError(try JobsServeClient.answer(line("E_SUPERSEDED"), id: "7", name: "vani jobs list", timeout: 30)) {
            XCTAssertEqual($0 as? VaniCallCancelled, VaniCallCancelled(command: "vani jobs list"))
        }
        XCTAssertThrowsError(try JobsServeClient.answer(line("E_TIMEOUT"), id: "7", name: "vani jobs list", timeout: 30)) {
            XCTAssertEqual(($0 as? BankError)?.description, "vani jobs list did not finish within 30 s")
        }
        for fallBack in ["E_BUSY", "E_BAD_REQUEST", "E_INTERNAL", "E_TOO_LARGE", "E_SOMETHING_NEW"] {
            XCTAssertNil(try JobsServeClient.answer(line(fallBack), id: "7", name: "vani jobs list", timeout: 30), fallBack)
        }
        XCTAssertNil(try JobsServeClient.answer(line("E_COMMAND"), id: "8", name: "n", timeout: 30), "another request's line")
        // A success in a layout okResult does not read still yields the result's value.
        let spaced = Data(#"{ "ok": true, "id": "7", "result": {"a": [1, 2]} }"#.utf8)
        guard case let .reply(data)? = try JobsServeClient.answer(spaced, id: "7", name: "n", timeout: 30) else {
            return XCTFail("no reply")
        }
        XCTAssertEqual(try JSONSerialization.jsonObject(with: data) as? [String: [Int]], ["a": [1, 2]])
    }

    // MARK: against the real vani (build/vani; skipped when it is not built)

    private func realVani() throws -> URL {
        let vani = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().appendingPathComponent("build/vani")
        guard FileManager.default.isExecutableFile(atPath: vani.path) else {
            throw XCTSkip("no Go vani at \(vani.path); build it to run the contract test")
        }
        return vani
    }

    private func ledger(_ state: URL) throws {
        let dir = state.appendingPathComponent("ledger")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        var lines: [String] = []
        for i in 0..<12 {
            let key = "gh:co\(i % 3):\(i)", at = "2026-10-\(10 + i)T12:00:00Z"
            let status = ["digested", "scored", "live"][i % 3]
            let desc = "Go and Rust on Kubernetes. Pay: $\(150 + i),000 - $\(200 + i),000 per year."
            lines.append(#"{"v":1,"at":"\#(at)","key":"\#(key)","status":"\#(status)","reason":"new","posting":{"key":"\#(key)","ats":"gh","company":"Co \#(i % 3)","title":"Engineer \#(i)","description":"\#(desc)","seen_at":"\#(at)"},"annotations":{"triage.role_fit":"strong_fit"}}"#)
        }
        try Data((lines.joined(separator: "\n") + "\n").utf8).write(to: dir.appendingPathComponent("events.jsonl"))
    }

    /// Waits until serve has said hello, asking (which starts it) until then.
    private func waitReady(_ serve: JobsServeClient, _ c: JobsClient) throws {
        let deadline = Date().addingTimeInterval(60)
        while !serve.isReady {
            _ = try c.list(.new)
            guard Date() < deadline else { return XCTFail("serve never said hello: \(serve.unavailable ?? "no reason")") }
            Thread.sleep(forTimeInterval: 0.05)
        }
    }

    /// The same request through serve and through the command decodes alike; a serve that dies
    /// is not waited on (the command answers), is started once more, and is not started a third
    /// time.
    func testServeAnswersAsTheCommandAndFallsBack() throws {
        let vani = try realVani()
        let state = try tempDir(self)
        try ledger(state)
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: state.path)
        defer { serve.stop() }
        let viaServe = JobsClient(vaniBinary: vani, stateDir: state.path, serve: serve)
        let direct = JobsClient(vaniBinary: vani, stateDir: state.path)

        XCTAssertEqual(try viaServe.list(.new).jobs.map(\.key), try direct.list(.new).jobs.map(\.key),
                       "before serve has said hello, the command answers")
        try waitReady(serve, viaServe)
        let before = serve.answered
        for (sort, view) in [(JobSort.standard, JobView.new), (.company, .all), (.salary, .new)] {
            let a = try viaServe.list(view, sort: sort), b = try direct.list(view, sort: sort)
            XCTAssertEqual(a.jobs.map(\.key), b.jobs.map(\.key), "\(view) \(sort)")
            XCTAssertEqual(a.total, b.total)
            XCTAssertEqual(a.jobs.map(\.priority), b.jobs.map(\.priority))
        }
        XCTAssertEqual(try viaServe.stats(.new).total, try direct.stats(.new).total)
        XCTAssertEqual(try viaServe.show("gh:co0:0").title, "Engineer 0")
        XCTAssertThrowsError(try viaServe.show("gh:nope:1"), "the command's failure, thrown as the command's")
        XCTAssertEqual(serve.answered - before, 6, "every request went to serve")

        // Serve dies: the next request runs the command, and serve starts again after the backoff.
        for start in 1...2 {
            guard let pid = serve.pid else { return XCTFail("no serve running before death \(start)") }
            kill(pid, SIGKILL)
            let answered = serve.answered
            XCTAssertEqual(try viaServe.list(.new).jobs.map(\.key), try direct.list(.new).jobs.map(\.key))
            XCTAssertEqual(serve.answered, answered, "a dead serve answered nothing")
            if start == 1 {
                Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
                try waitReady(serve, viaServe)
                XCTAssertEqual(try viaServe.list(.new).jobs.map(\.key), try direct.list(.new).jobs.map(\.key))
                XCTAssertGreaterThan(serve.answered, answered, "the restarted serve answers")
            }
        }
        Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
        _ = try viaServe.list(.new)
        XCTAssertNotNil(serve.unavailable, "a serve that stopped twice is not started a third time")
        XCTAssertFalse(serve.isReady)
    }

    /// A list cancelled while serve computes it throws at once, and serve goes on answering.
    func testCancelledServeRequest() throws {
        let vani = try realVani()
        let state = try tempDir(self)
        try ledger(state)
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: state.path)
        defer { serve.stop() }
        let c = JobsClient(vaniBinary: vani, stateDir: state.path, serve: serve)
        try waitReady(serve, c)
        let flag = CancelFlag()
        flag.set()
        XCTAssertThrowsError(try c.list(.new, cancellation: flag)) { XCTAssertTrue($0 is VaniCallCancelled) }
        XCTAssertFalse(try c.list(.new).jobs.isEmpty)
    }

    // MARK: export, against a fake vani

    /// A write serve took and did not settle throws; only a refusal made before the command ran
    /// lets the command run it.
    func testAnswerForAWrite() throws {
        func line(_ code: String) -> Data {
            Data(#"{"id":"7","ok":false,"error":{"code":"\#(code)","message":"why"}}"#.utf8)
        }
        let name = "vani jobs export"
        XCTAssertEqual(try JobsServeClient.answer(line("E_COMMAND"), id: "7", name: name, timeout: 30, writes: true), .failed(message: "why"))
        for refused in ["E_BUSY", "E_BAD_REQUEST", "E_TOO_LARGE"] {
            XCTAssertNil(try JobsServeClient.answer(line(refused), id: "7", name: name, timeout: 30, writes: true), refused)
        }
        XCTAssertThrowsError(try JobsServeClient.answer(line("E_TIMEOUT"), id: "7", name: name, timeout: 120, writes: true)) {
            XCTAssertEqual(($0 as? BankError)?.description, "vani jobs export did not finish in vani jobs serve (why); nothing was written",
                           "serve's deadline, not this wait's 120 s")
        }
        for unsettled in [line("E_INTERNAL"), line("E_SOMETHING_NEW"), Data("not json".utf8),
                          Data(#"{"id":"7","ok":true}"#.utf8)] {
            XCTAssertThrowsError(try JobsServeClient.answer(unsettled, id: "7", name: name, timeout: 30, writes: true)) {
                XCTAssertTrue(($0 as? BankError)?.description.contains("did not settle") == true, "\($0)")
            }
        }
    }

    /// A vani at dir/vani whose \`jobs serve\` says hello offering \`ops\` and, for an export,
    /// replies (\`onExport\` "reply") or exits with the request open ("die"); anything else it
    /// refuses. Run as a command, it appends its arguments to dir/ran and prints an export reply.
    private func fakeVani(offering ops: [String], onExport: String) throws -> (vani: URL, ran: URL) {
        let dir = try tempDir(self)
        let vani = dir.appendingPathComponent("vani"), ran = dir.appendingPathComponent("ran")
        let list = ops.map { "\"\($0)\"" }.joined(separator: ",")
        let reply = #"{"path":"/x.xlsx","rows":1,"total":1,"view":"new","sort":"default","missing":[]}"#
        let script = #"""
        #!/bin/sh
        if [ "$2" = serve ]; then
          while IFS= read -r line; do
            id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
            case "$line" in
              *'"op":"hello"'*) printf '{"id":"%s","ok":true,"result":{"protocol":1,"ops":[\#(list)]}}\n' "$id" ;;
              *'"op":"export"'*) [ \#(onExport) = die ] && exit 1; printf '{"id":"%s","ok":true,"result":\#(reply)}\n' "$id" ;;
              *) printf '{"id":"%s","ok":false,"error":{"code":"E_BAD_REQUEST","message":"fake"}}\n' "$id" ;;
            esac
          done
          exit 0
        fi
        echo "$@" >> '\#(ran.path)'
        cat > /dev/null
        printf '%s\n' '\#(reply)'
        """#
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vani.path)
        return (vani, ran)
    }

    /// Starts serve and waits for its hello, at most 30 s.
    private func waitServed(_ serve: JobsServeClient) throws {
        let deadline = Date().addingTimeInterval(30)
        while !serve.isReady {
            _ = try serve.ask(op: "list", args: [], timeout: 5)
            guard Date() < deadline else { return XCTFail("serve never said hello: \(serve.unavailable ?? "no reason")") }
            Thread.sleep(forTimeInterval: 0.05)
        }
    }

    /// An export goes to a serve that offers it, never to the command.
    func testExportGoesToServe() throws {
        let (vani, ran) = try fakeVani(offering: ["gaps", "hello", "list", "show", "stats", "export"], onExport: "reply")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        let before = serve.answered
        XCTAssertEqual(try c.export(.new, .keys(["gh:a:1"]), to: URL(fileURLWithPath: "/x.xlsx"), already: .include).rows, 1)
        XCTAssertEqual(try c.exportCheck(.new, .top(100)).rows, 1)
        XCTAssertEqual(serve.answered - before, 2, "both went to serve")
        XCTAssertFalse(FileManager.default.fileExists(atPath: ran.path), "the command ran")
    }

    /// A serve from before export (its hello does not offer it) stays in use for the views, and an
    /// export runs the command.
    func testExportRunsTheCommandWhenServeDoesNotOfferIt() throws {
        let (vani, ran) = try fakeVani(offering: ["gaps", "hello", "list", "show", "stats"], onExport: "reply")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        let before = serve.answered
        XCTAssertEqual(try c.export(.new, .top(100), to: URL(fileURLWithPath: "/x.xlsx"), already: .include).rows, 1)
        XCTAssertEqual(serve.answered, before, "serve was asked an op it does not offer")
        XCTAssertTrue(try String(contentsOf: ran, encoding: .utf8).contains("jobs export --json"))
        XCTAssertTrue(serve.isReady)
        XCTAssertNil(serve.unavailable, "a serve without export is not disabled")
    }

    /// A serve that dies with an export open may have written it: the export throws and is not run
    /// again as the command. A dry run, which writes nothing, runs the command instead.
    func testExportServeDiedIsNotRunAgain() throws {
        let (vani, ran) = try fakeVani(offering: ["gaps", "hello", "list", "show", "stats", "export"], onExport: "die")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        XCTAssertThrowsError(try c.export(.new, .top(100), to: URL(fileURLWithPath: "/x.xlsx"), already: .skip)) {
            XCTAssertTrue(($0 as? BankError)?.description.contains("did not settle") == true, "\($0)")
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: ran.path), "the export ran a second time as the command")

        Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
        try waitServed(serve)
        XCTAssertEqual(try c.exportCheck(.new, .top(100)).rows, 1, "the dry run's command answers")
        XCTAssertTrue(try String(contentsOf: ran, encoding: .utf8).contains("--dry-run"))
    }

    /// An export waits as long as the client was told: the app's client 120 s, a client given only a
    /// timeout that timeout.
    func testExportTimeout() {
        let vani = URL(fileURLWithPath: "/x/vani")
        XCTAssertEqual(DraftSettings().jobsClient(vaniBinary: vani).exportTimeout, JobsClient.exportTimeout)
        XCTAssertEqual(JobsClient(vaniBinary: vani, timeout: 10).exportTimeout, 10)
        XCTAssertEqual(JobsClient(vaniBinary: vani, timeout: 10, exportTimeout: 99).exportTimeout, 99)
    }

    /// A request longer than serve reads runs the command rather than be refused unrouted.
    func testOversizedExportRunsTheCommand() throws {
        let (vani, ran) = try fakeVani(offering: ["gaps", "hello", "list", "show", "stats", "export"], onExport: "reply")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        let key = "gh:" + String(repeating: "k", count: 1000)
        let keys = Array(repeating: key, count: JobsServeClient.maxRequestBytes / 1000 + 1)
        let before = serve.answered
        XCTAssertNoThrow(try c.export(.new, .keys(Array(keys.prefix(JobsClient.maxExportRows))), to: URL(fileURLWithPath: "/x.xlsx"), already: .include))
        XCTAssertEqual(serve.answered, before, "an oversized request was sent")
        XCTAssertTrue(FileManager.default.fileExists(atPath: ran.path))
    }

    // MARK: mark, stage and note, against a fake vani

    /// A vani at dir/vani whose `jobs serve` says hello offering `ops` and, for `mark` or `note`,
    /// replies (`onWrite` "reply") or exits with the request open ("die"); anything else it
    /// refuses. Run as a command, it appends its arguments to dir/ran and prints a job reply.
    private func fakeWriteVani(offering ops: [String], onWrite: String) throws -> (vani: URL, ran: URL) {
        let dir = try tempDir(self)
        let vani = dir.appendingPathComponent("vani"), ran = dir.appendingPathComponent("ran")
        let list = ops.map { "\"\($0)\"" }.joined(separator: ",")
        let reply = #"{"key":"gh:a:1","company":"Acme","title":"Engineer","url":"https://x/1","status":"triaged","first_seen":"2026-10-10T12:00:00Z","last_seen":"2026-10-10T12:00:00Z","mark":"saved","stage":"interview","note":"check equity"}"#
        let script = #"""
        #!/bin/sh
        if [ "$2" = serve ]; then
          while IFS= read -r line; do
            id=$(printf '%s' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
            case "$line" in
              *'"op":"hello"'*) printf '{"id":"%s","ok":true,"result":{"protocol":1,"ops":[\#(list)]}}\n' "$id" ;;
              *'"op":"mark"'*|*'"op":"note"'*) [ \#(onWrite) = die ] && exit 1; printf '{"id":"%s","ok":true,"result":\#(reply)}\n' "$id" ;;
              *) printf '{"id":"%s","ok":false,"error":{"code":"E_BAD_REQUEST","message":"fake"}}\n' "$id" ;;
            esac
          done
          exit 0
        fi
        echo "$@" >> '\#(ran.path)'
        printf '%s\n' '\#(reply)'
        """#
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vani.path)
        return (vani, ran)
    }

    /// mark, stage and note go to a serve that offers them, never to the command.
    func testMarkStageAndNoteGoToServe() throws {
        let (vani, ran) = try fakeWriteVani(offering: ["gaps", "hello", "list", "mark", "note", "show", "stats"], onWrite: "reply")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        let before = serve.answered
        XCTAssertEqual(try c.mark("gh:a:1", .saved).mark, .saved)
        XCTAssertEqual(try c.stage("gh:a:1", .interview).stage, .interview)
        XCTAssertEqual(try c.note("gh:a:1", "check equity").note, "check equity")
        XCTAssertEqual(serve.answered - before, 3, "mark, stage and note all went to serve")
        XCTAssertFalse(FileManager.default.fileExists(atPath: ran.path), "the command ran")
    }

    /// A serve from before mark and note (its hello does not offer them) stays in use for the
    /// views, and mark, stage and note fall back cleanly to the command.
    func testMarkStageAndNoteFallBackWhenServeDoesNotOfferThem() throws {
        let (vani, ran) = try fakeWriteVani(offering: ["gaps", "hello", "list", "show", "stats"], onWrite: "reply")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        let before = serve.answered
        XCTAssertEqual(try c.mark("gh:a:1", .saved).mark, .saved)
        XCTAssertEqual(try c.stage("gh:a:1", .interview).stage, .interview)
        XCTAssertEqual(try c.note("gh:a:1", "check equity").note, "check equity")
        XCTAssertEqual(serve.answered, before, "serve was asked an op it does not offer")
        let log = try String(contentsOf: ran, encoding: .utf8)
        XCTAssertTrue(log.contains("jobs mark --json gh:a:1 saved"))
        XCTAssertTrue(log.contains("jobs mark --json gh:a:1 interview"))
        XCTAssertTrue(log.contains("jobs note --json gh:a:1 check equity"))
        XCTAssertTrue(serve.isReady)
        XCTAssertNil(serve.unavailable, "a serve without mark and note is not disabled")
    }

    /// A serve that dies with a mark or note open may have committed it: the call throws an
    /// unsettled error and is not run again as the command.
    func testMarkAndNoteServeDiedAreNotRunAgain() throws {
        let (vani, ran) = try fakeWriteVani(offering: ["gaps", "hello", "list", "mark", "note", "show", "stats"], onWrite: "die")
        let serve = JobsServeClient(binary: vani, configPath: nil, stateDir: nil)
        defer { serve.stop() }
        try waitServed(serve)
        let c = JobsClient(vaniBinary: vani, serve: serve)
        XCTAssertThrowsError(try c.mark("gh:a:1", .saved)) {
            let msg = ($0 as? BankError)?.description ?? ""
            XCTAssertTrue(msg.contains("did not settle"), "\(msg)")
            XCTAssertFalse(msg.contains("exported"), "non-export write should not mention export: \(msg)")
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: ran.path), "mark ran a second time as the command")

        Thread.sleep(forTimeInterval: JobsServeClient.restartBackoff + 0.2)
        try waitServed(serve)
        XCTAssertThrowsError(try c.note("gh:a:1", "hello")) {
            let msg = ($0 as? BankError)?.description ?? ""
            XCTAssertTrue(msg.contains("did not settle"), "\(msg)")
            XCTAssertFalse(msg.contains("exported"), "non-export write should not mention export: \(msg)")
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: ran.path), "note ran a second time as the command")
    }
}
