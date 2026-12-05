import Foundation
import XCTest
@testable import VaniApplyKit

/// The browser's page lookup against the real Go vani (build/vani; skipped when it is not built), over a
/// synthetic ledger in a temporary state folder and a config path that does not exist (vani's defaults):
/// never the owner's config or state. VaniProcess.environment has no VANI_NO_KEYCHAIN, so every vani
/// these tests start goes through a wrapper that sets it: a vani here never reads the owner's key.
final class JobsServeFindRealTests: XCTestCase {
    static let page = "https://boards.greenhouse.io/acme/jobs/1"
    static let unmatched = "https://boards.greenhouse.io/acme/jobs/999"
    static let added = "https://boards.greenhouse.io/acme/jobs/2"
    static let unnoted = "https://boards.greenhouse.io/acme/jobs/3"

    private func realVani() throws -> URL {
        let vani = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().appendingPathComponent("build/vani")
        guard FileManager.default.isExecutableFile(atPath: vani.path) else {
            throw XCTSkip("no Go vani at \(vani.path); build it to run the contract test")
        }
        return vani
    }

    /// One ledger event for a synthetic posting whose \`url\` a find matches.
    static func event(_ key: String, url: String, at: String) -> String {
        #"{"v":1,"at":"\#(at)","key":"\#(key)","status":"digested","reason":"new","posting":{"key":"\#(key)","ats":"gh","company":"Acme","title":"Engineer \#(key)","description":"Go and Rust on Kubernetes.","url":"\#(url)","seen_at":"\#(at)"},"annotations":{"triage.role_fit":"strong_fit"}}"#
    }

    /// A temp state folder whose ledger holds one posting at \`page\`, and a config path that does not exist.
    private func paths() throws -> (state: URL, config: String) {
        let root = try tempDir(self)
        let state = root.appendingPathComponent("state")
        let ledger = state.appendingPathComponent("ledger")
        try FileManager.default.createDirectory(at: ledger, withIntermediateDirectories: true)
        try Data((Self.event("gh:acme:1", url: Self.page, at: "2026-10-10T12:00:00Z") + "\n").utf8)
            .write(to: ledger.appendingPathComponent("events.jsonl"))
        return (state, root.appendingPathComponent("absent/config.json").path)
    }

    /// A wrapper that only sets VANI_NO_KEYCHAIN and execs \`vani\` (so a pid it starts is vani's own).
    private func keyless(_ vani: URL) throws -> URL {
        let w = try tempDir(self).appendingPathComponent("vani")
        try Data("#!/bin/sh\nVANI_NO_KEYCHAIN=1 exec '\(vani.path)' \"$@\"\n".utf8).write(to: w)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: w.path)
        return w
    }

    /// A keyless wrapper around \`vani\` that appends "<argv1> <argv2>" to \`runs\` and, as \`jobs serve\`, copies every
    /// request line serve reads to \`requests\`.
    private func wrapper(_ vani: URL) throws -> (vani: URL, dir: URL) {
        let dir = try tempDir(self)
        let script = """
        #!/bin/sh
        d='\(dir.path)'
        VANI_NO_KEYCHAIN=1; export VANI_NO_KEYCHAIN
        printf '%s %s\\n' "$1" "$2" >> "$d/runs"
        if [ "$2" = serve ]; then
          /usr/bin/tee -a "$d/requests" | '\(vani.path)' "$@"
          exit $?
        fi
        exec '\(vani.path)' "$@"
        """
        let w = dir.appendingPathComponent("vani")
        try Data(script.utf8).write(to: w)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: w.path)
        return (w, dir)
    }

    private func lines(_ dir: URL, _ name: String) -> [String] {
        guard let s = try? String(contentsOf: dir.appendingPathComponent(name), encoding: .utf8) else { return [] }
        return s.split(separator: "\n").map(String.init)
    }

    private func agent(vani: URL, state: URL, config: String) throws -> AgentJobsBackends {
        let settings = try tempDir(self)
        try DraftSettings(vaniConfig: config, vaniStateDir: state.path).save(to: settings)
        addTeardownBlock {
            JobsServeClient.stopShared()
            JobsServeClient.clearExiting()
        }
        return AgentJobsBackends(storeDir: settings, vaniBinary: vani)
    }

    private func decode(_ r: (match: Data?, error: String?)) throws -> JobMatch {
        guard let data = r.match else { throw BankError(r.error ?? "no match and no error") }
        return try JSONDecoder().decode(JobMatch.self, from: data)
    }

    /// a: the real serve's hello offers find.
    func testRealHelloOffersFind() throws {
        let vani = try realVani()
        let (state, config) = try paths()
        let p = Process()
        p.executableURL = vani
        p.arguments = ["jobs", "serve"]
        p.environment = VaniProcess.environment(configPath: config, stateDir: state.path)
            .merging(["VANI_NO_KEYCHAIN": "1"]) { _, new in new }
        let input = Pipe(), output = Pipe()
        p.standardInput = input
        p.standardOutput = output
        p.standardError = FileHandle.nullDevice
        try p.run()
        defer { if p.isRunning { p.terminate() } }
        let started = Date()
        input.fileHandleForWriting.write(Data(#"{"id":"h1","op":"hello","params":{"protocol":1,"host":"test"}}"#.utf8 + [UInt8(ascii: "\n")]))
        var line = Data()
        while !line.contains(UInt8(ascii: "\n")) {
            let chunk = output.fileHandleForReading.availableData
            if chunk.isEmpty { break }
            line.append(chunk)
        }
        print("real serve: hello after \(String(format: "%.3f", Date().timeIntervalSince(started))) s (synthetic 1-record ledger)")
        try input.fileHandleForWriting.close()
        let hello = try JSONDecoder().decode(JobsServeClient.HelloResponse.self, from: Data(line.prefix { $0 != UInt8(ascii: "\n") }))
        XCTAssertTrue(hello.ok)
        XCTAssertEqual(hello.result?.protocol, JobsServeClient.protocolVersion)
        XCTAssertTrue(hello.result?.ops.contains("find") == true, "\(hello.result?.ops ?? [])")
        XCTAssertTrue(JobsServeClient.requiredOps.isSubset(of: Set(hello.result?.ops ?? [])))
    }

    /// b and c: the agent's finds go to the real serve and decode as the command's; after a write,
    /// the next find carries --fresh, the real serve accepts it, and a posting appended just before is found.
    func testRealAgentFindsMatchTheCommandAndReadTheirWrites() throws {
        let vani = try realVani()
        let (state, config) = try paths()
        let w = try wrapper(vani)
        let a = try agent(vani: w.vani, state: state, config: config)
        let direct = JobsClient(vaniBinary: try keyless(vani), configPath: config, stateDir: state.path, timeout: 30)

        // The first find waits for the real serve's hello within the agent's 4 s budget.
        let viaAgent = try decode(a.find.find(url: Self.page))
        XCTAssertEqual(viaAgent, try direct.find(url: Self.page))
        XCTAssertEqual(viaAgent.job?.key, "gh:acme:1")
        let none = try decode(a.find.find(url: Self.unmatched))
        XCTAssertEqual(none, try direct.find(url: Self.unmatched))
        XCTAssertEqual(none.matches, 0)
        XCTAssertNil(none.job)

        // c: a posting appended to the ledger, the write noted as an ingest notes it.
        let events = state.appendingPathComponent("ledger/events.jsonl")
        let h = try FileHandle(forWritingTo: events)
        try h.seekToEnd()
        try h.write(contentsOf: Data((Self.event("gh:acme:2", url: Self.added, at: "2026-10-11T12:00:00Z") + "\n").utf8))
        try h.close()
        JobsServeClient.shared(binary: w.vani, configPath: config, stateDir: state.path, findOnly: true).ledgerWritten()
        let fresh = try decode(a.find.find(url: Self.added))
        XCTAssertEqual(fresh.job?.key, "gh:acme:2", "the find after the write did not see it")
        XCTAssertEqual(fresh, try direct.find(url: Self.added))
        _ = try decode(a.find.find(url: Self.page))

        // A write the agent was not told of (the daemon's, say): printed, not asserted, to show
        // whether the resident serve sees it without --fresh.
        let h2 = try FileHandle(forWritingTo: events)
        try h2.seekToEnd()
        try h2.write(contentsOf: Data((Self.event("gh:acme:3", url: Self.unnoted, at: "2026-10-12T12:00:00Z") + "\n").utf8))
        try h2.close()
        let unnoted = try decode(a.find.find(url: Self.unnoted))
        print("real serve: a write not noted with ledgerWritten() is \(unnoted.job?.key == "gh:acme:3" ? "seen" : "not seen") by the next find (no --fresh)")

        let finds = lines(w.dir, "requests").filter { $0.contains(#""op":"find""#) }
        XCTAssertEqual(finds.map { $0.contains(#""--fresh""#) }, [false, false, true, false, false])
        XCTAssertEqual(lines(w.dir, "runs"), ["jobs serve"], "a command ran beside the real serve")
        XCTAssertEqual(JobsServeClient.shared(binary: w.vani, configPath: config, stateDir: state.path, findOnly: true).answered, 5)
    }

    /// d: a URL the agent's own check passes and Go's normaliser refuses is an error to the caller, and
    /// the command is not run for it.
    func testRealServeRefusalIsAnErrorWithNoCommand() throws {
        let vani = try realVani()
        let (state, config) = try paths()
        let w = try wrapper(vani)
        let a = try agent(vani: w.vani, state: state, config: config)
        let candidates = ["https://x.example/a%zz", "https://x.example:port/a", "https://x.example/a%"]
        let passing = candidates.filter { JobLinks.checkedURL($0) != nil }
        print("real serve: URLs checkedURL passes and Go refuses: \(passing.count) of \(candidates.count): \(passing)")
        XCTAssertFalse(passing.isEmpty, "no URL found that passes checkedURL and Go refuses")
        XCTAssertNotNil(a.find.find(url: Self.page).match) // serve is up
        for url in passing {
            let r = a.find.find(url: url)
            XCTAssertNil(r.match, url)
            XCTAssertTrue(r.error?.contains("not a usable http(s) URL") == true, "\(url): \(r.error ?? "nil")")
        }
        XCTAssertEqual(lines(w.dir, "runs"), ["jobs serve"], "the command ran for a URL serve refused")
    }

    /// e, and the timings: start to hello, the first find's latency, and stopServe ending the real child.
    func testRealServeTimingsAndStop() throws {
        let vani = try realVani()
        let (state, config) = try paths()
        let k = try keyless(vani)
        let a = try agent(vani: k, state: state, config: config)
        let serve = JobsServeClient.shared(binary: k, configPath: config, stateDir: state.path, findOnly: true)
        let started = Date()
        serve.start()
        let deadline = Date().addingTimeInterval(60)
        while !serve.isReady, Date() < deadline { Thread.sleep(forTimeInterval: 0.005) }
        XCTAssertTrue(serve.isReady, serve.unavailable ?? "no hello in 60 s")
        let hello = Date().timeIntervalSince(started)
        let t0 = Date()
        XCTAssertEqual(try decode(a.find.find(url: Self.page)).job?.key, "gh:acme:1")
        let first = Date().timeIntervalSince(t0)
        let t1 = Date()
        _ = try decode(a.find.find(url: Self.unmatched))
        let second = Date().timeIntervalSince(t1)
        print(String(format: "real serve: start->hello %.3f s, first find %.3f s, second (unmatched) find %.3f s (synthetic 1-record ledger)", hello, first, second))

        let pid = try XCTUnwrap(serve.pid)
        let stopped = Date()
        XCTAssertTrue(AgentJobsBackends.stopServe())
        let took = Date().timeIntervalSince(stopped)
        print(String(format: "real serve: stopServe took %.3f s", took))
        XCTAssertEqual(kill(pid, 0), -1, "the real serve outlived stopServe")
        XCTAssertLessThanOrEqual(took, 2 * VaniProcess.terminationGrace + 1, "past stopAndWait's bound")
    }
}
