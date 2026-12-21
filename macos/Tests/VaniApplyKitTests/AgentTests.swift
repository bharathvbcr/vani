import Foundation
import XCTest
@testable import VaniApplyKit

/// An AgentClient backed by an in-process job table, so the protocol is tested
/// without launchd or XPC.
struct LocalAgent: AgentClient {
    let jobs: AgentJobs
    func start(kind: String, request: Data) -> [String: Any] {
        let r = jobs.start(kind: kind, request: request)
        if let id = r.id { return ["job": id] }
        return ["error": r.error ?? "", "code": r.error == "busy" ? "busy" : "bad_request"]
    }
    func result(job: String) -> [String: Any] {
        let r = jobs.result(job: job)
        if r.pending { return ["pending": true] }
        guard let data = r.data, let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return ["error": r.error ?? "none", "code": "agent"]
        }
        return ["done": true, "reply": obj]
    }
}

final class Clock: @unchecked Sendable {
    private let lock = NSLock()
    private var t = Date(timeIntervalSince1970: 1_000_000)
    func now() -> Date { lock.lock(); defer { lock.unlock() }; return t }
    func advance(_ s: TimeInterval) { lock.lock(); t += s; lock.unlock() }
}

func waitDone(_ jobs: AgentJobs, _ id: String, file: StaticString = #filePath, line: UInt = #line) -> (Data?, String?) {
    for _ in 0..<200 {
        let r = jobs.result(job: id)
        if !r.pending { return (r.data, r.error) }
        Thread.sleep(forTimeInterval: 0.01)
    }
    XCTFail("job never finished", file: file, line: line)
    return (nil, nil)
}

final class AgentTests: XCTestCase {
    override func tearDown() {
        let leaked = XPCAgentClient.replyWaitHook.wait != nil
        XPCAgentClient.replyWaitHook.wait = nil
        XCTAssertFalse(leaked, "replyWaitHook leaked past the test")
        super.tearDown()
    }

    func testJobRunsOnceAndItsResultIsHandedOutOnce() throws {
        let jobs = AgentJobs { kind, req in Data(#"{"kind":"\#(kind.rawValue)","n":\#(req.count)}"#.utf8) }
        let s = jobs.start(kind: "suggest", request: Data(#"{"fields":[]}"#.utf8))
        let id = try XCTUnwrap(s.id, s.error ?? "")
        let (data, _) = waitDone(jobs, id)
        let obj = try XCTUnwrap(try JSONSerialization.jsonObject(with: XCTUnwrap(data)) as? [String: Any])
        XCTAssertEqual(obj["kind"] as? String, "suggest")
        XCTAssertNotNil(jobs.result(job: id).error, "a fetched result is gone")
        XCTAssertFalse(jobs.hasWork)
    }

    func testOneJobAtATime() throws {
        let gate = DispatchSemaphore(value: 0)
        let jobs = AgentJobs { _, _ in gate.wait(); return Data("{}".utf8) }
        let first = try XCTUnwrap(jobs.start(kind: "draft", request: Data("{}".utf8)).id)
        XCTAssertEqual(jobs.start(kind: "draft", request: Data("{}".utf8)).error, "busy")
        XCTAssertTrue(jobs.result(job: first).pending)
        XCTAssertTrue(jobs.hasWork)
        gate.signal()
        _ = waitDone(jobs, first)
        XCTAssertNotNil(jobs.start(kind: "draft", request: Data("{}".utf8)).id, "free again once finished")
        gate.signal()
    }

    func testAutofillKindBounds() {
        XCTAssertEqual(JobKind(rawValue: "autofill"), .autofill)
        // vani bounds the CLI at 150 s by default and the run 30 s past it: the job outlives both.
        XCTAssertGreaterThanOrEqual(JobKind.autofill.timeout, 180)
        XCTAssertEqual(JobKind.autofill.maxRequestBytes, 768 * 1024)
        XCTAssertLessThan(JobKind.autofill.maxRequestBytes, NativeMessaging.maxReplyBytes, "a request the browser can send in one message")
        XCTAssertFalse(JobKind.autofill.buildsResume)
        XCTAssertTrue(JobKind.autofill.usesModel, "the manvi provider needs the account launcher")
        // A CLI provider runs on its own login: no key, no launcher. Manvi or an unreadable request: the usual keys.
        // Omitted or empty "provider" resolves against defaultAutofillProvider (which defaults to "claude-code").
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":"claude-code"}"#.utf8)))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":"antigravity"}"#.utf8)))
        XCTAssertTrue(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":"manvi"}"#.utf8)))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1}"#.utf8)))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":""}"#.utf8)))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1}"#.utf8), defaultAutofillProvider: "antigravity"))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":""}"#.utf8), defaultAutofillProvider: "antigravity"))
        XCTAssertTrue(JobKind.autofill.usesModel(input: Data(#"{"v":1}"#.utf8), defaultAutofillProvider: "manvi"))
        XCTAssertTrue(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":""}"#.utf8), defaultAutofillProvider: "manvi"))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":"claude-code"}"#.utf8), defaultAutofillProvider: "manvi"))
        XCTAssertFalse(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":"antigravity"}"#.utf8), defaultAutofillProvider: "manvi"))
        XCTAssertTrue(JobKind.autofill.usesModel(input: Data(#"{"v":1,"provider":"manvi"}"#.utf8), defaultAutofillProvider: "claude-code"))
        XCTAssertTrue(JobKind.autofill.usesModel(input: Data("not json".utf8)))
        XCTAssertTrue(JobKind.autofill.usesModel(input: Data("not json".utf8), defaultAutofillProvider: "claude-code"))
        XCTAssertTrue(JobKind.draft.usesModel(input: Data(#"{"provider":"claude-code"}"#.utf8)), "only autofill reads the provider")
        XCTAssertTrue(JobKind.draft.usesModel(input: Data(#"{"v":1}"#.utf8), defaultAutofillProvider: "claude-code"), "only autofill reads the default provider")
        let jobs = AgentJobs { kind, _ in Data(#"{"kind":"\#(kind.rawValue)"}"#.utf8) }
        XCTAssertNil(jobs.start(kind: "autofill", request: Data(#"{"v":1}"#.utf8)).error)
        XCTAssertNotNil(jobs.start(kind: "autofill", request: Data(repeating: 0x20, count: JobKind.autofill.maxRequestBytes + 1)).error)
    }

    func testRefusesBadJobsBeforeRunning() {
        let ran = NSLock()
        nonisolated(unsafe) var count = 0
        let jobs = AgentJobs { _, _ in ran.lock(); count += 1; ran.unlock(); return Data("{}".utf8) }
        XCTAssertNotNil(jobs.start(kind: "rm", request: Data("{}".utf8)).error)
        XCTAssertNotNil(jobs.start(kind: "draft", request: Data()).error)
        XCTAssertNotNil(jobs.start(kind: "draft", request: Data("[1]".utf8)).error, "not an object")
        XCTAssertNotNil(jobs.start(kind: "draft", request: Data("{nope".utf8)).error)
        XCTAssertNotNil(jobs.start(kind: "draft", request: Data(repeating: 0x20, count: JobKind.draft.maxRequestBytes + 1)).error)
        XCTAssertNotNil(jobs.result(job: "no-such-job").error)
        Thread.sleep(forTimeInterval: 0.05)
        ran.lock(); XCTAssertEqual(count, 0); ran.unlock()
    }

    func testUnfetchedResultsExpire() throws {
        let clock = Clock()
        let ran = DispatchSemaphore(value: 0)
        let jobs = AgentJobs(ttl: 60, now: clock.now) { _, _ in ran.signal(); return Data("{}".utf8) }
        let id = try XCTUnwrap(jobs.start(kind: "draft", request: Data("{}".utf8)).id)
        XCTAssertEqual(ran.wait(timeout: .now() + 2), .success)
        // The runner returned; give the table a moment to record the result.
        for _ in 0..<200 where !jobs.isFinished(id) { Thread.sleep(forTimeInterval: 0.01) }
        clock.advance(59)
        XCTAssertTrue(jobs.hasWork, "kept within the ttl")
        clock.advance(2)
        XCTAssertNotNil(jobs.result(job: id).error, "expired")
        XCTAssertFalse(jobs.hasWork)
    }

    func testRunJobRunsTheNamedSubcommand() throws {
        let vani = try fakeVani(self, body: """
        #!/bin/sh
        cat >/dev/null
        k=unset
        [ "$OPENROUTER_API_KEY" = "or-test" ] && k=match
        printf '{"fields":[{"id":"q1","status":"manual","sub":"%s","or":"%s"}]}\\n' "$1" "$k"
        """)
        func first(_ data: Data) throws -> [String: Any] {
            let obj = try XCTUnwrap(try JSONSerialization.jsonObject(with: data) as? [String: Any])
            return try XCTUnwrap((obj["fields"] as? [[String: Any]])?.first)
        }
        // A config path that does not exist reads as decide.provider openrouter, whatever the
        // owner's own config chooses, so the key travels as OPENROUTER_API_KEY.
        let noConfig = "/nonexistent/vani-agent-test/config.json"
        let runner = DraftRunner(vaniBinary: vani, configPath: noConfig, key: { nil }, decisionKey: { "or-test" })
        let suggest = try first(runner.runJob(.suggest, input: Data(#"{"fields":[]}"#.utf8)))
        XCTAssertEqual(suggest["sub"] as? String, "suggest")
        XCTAssertEqual(suggest["or"] as? String, "match", "suggest gets the decision model's key")
        XCTAssertEqual(try first(runner.runJob(.draft, input: Data("{}".utf8)))["or"] as? String, "unset", "a draft never gets it")
        // A Keychain refusal for the decision key is not fatal: vani falls back to Claude.
        let denied = DraftRunner(vaniBinary: vani, configPath: noConfig, key: { nil }, decisionKey: { throw BankError("denied") })
        XCTAssertEqual(try first(denied.runJob(.suggest, input: Data("{}".utf8)))["or"] as? String, "unset")

        let garbage = try fakeVani(self, body: "#!/bin/sh\ncat >/dev/null\necho nope\n")
        let bad = try XCTUnwrap(try JSONSerialization.jsonObject(with: DraftRunner(vaniBinary: garbage, key: { nil }, decisionKey: { nil }).runJob(.suggest, input: Data("{}".utf8))) as? [String: Any])
        XCTAssertEqual(bad["code"] as? String, "provider")
        let missing = try XCTUnwrap(try JSONSerialization.jsonObject(with: DraftRunner(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani"), key: { nil }, decisionKey: { nil }).runJob(.draft, input: Data("{}".utf8))) as? [String: Any])
        XCTAssertEqual(missing["code"] as? String, "config")
    }

    func testProtocolJobOpsFromBothBrowsers() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = LocalAgent(jobs: AgentJobs { _, _ in Data(#"{"fields":[{"id":"q1","status":"drafted","draft":"Because."}]}"#.utf8) })
        for source in [Source.safari, .chrome] {
            let started = NativeProtocol.handle(["op": "jobStart", "kind": "suggest", "request": ["fields": [["id": "q1", "label": "Why us?", "kind": "textarea"]]]],
                                                store: store, source: source, agent: agent)
            let id = try XCTUnwrap(started["job"] as? String, "\(started)")
            var reply: [String: Any] = ["pending": true]
            for _ in 0..<200 where reply["pending"] as? Bool == true {
                reply = NativeProtocol.handle(["op": "jobResult", "job": id], store: store, source: source, agent: agent)
                Thread.sleep(forTimeInterval: 0.01)
            }
            XCTAssertEqual(reply["done"] as? Bool, true, "\(reply)")
            let fields = (reply["reply"] as? [String: Any])?["fields"] as? [[String: Any]]
            XCTAssertEqual(fields?.first?["draft"] as? String, "Because.")
        }
        let raw = try String(contentsOf: store.directory.appendingPathComponent("activity.jsonl"), encoding: .utf8)
        XCTAssertFalse(raw.contains("Why us"), "labels must not reach the log")

        for bad: [String: Any] in [
            ["op": "jobStart", "kind": "shell", "request": [:]],
            ["op": "jobStart", "kind": "suggest"],
            ["op": "jobStart", "kind": "suggest", "request": "text"],
            ["op": "jobResult"],
            ["op": "jobResult", "job": String(repeating: "x", count: 65)],
        ] {
            XCTAssertEqual(NativeProtocol.handle(bad, store: store, source: .safari, agent: agent)["code"] as? String, "bad_request", "\(bad)")
        }
        let none = NativeProtocol.handle(["op": "jobStart", "kind": "suggest", "request": [:]], store: store, source: .safari)
        XCTAssertEqual(none["code"] as? String, "unsupported", "no agent client, no jobs")
    }

    func testUnansweredKeychainPromptIsBounded() throws {
        let vani = try fakeVani(self, body: "#!/bin/sh\ncat >/dev/null\necho '{\"fields\":[]}'\n")
        let hang: KeyLookup = { Thread.sleep(forTimeInterval: 5); return "late" }

        // The Anthropic key is required: a prompt nobody answers fails the job, quickly.
        let started = Date()
        let r = DraftRunner(vaniBinary: vani, keychainTimeout: 0.3, key: hang, decisionKey: { nil })
        let reply = try XCTUnwrap(try JSONSerialization.jsonObject(with: r.runJob(.suggest, input: Data("{}".utf8))) as? [String: Any])
        XCTAssertEqual(reply["code"] as? String, "keychain")
        XCTAssertLessThan(Date().timeIntervalSince(started), 2)

        // The decision key is optional: a hung prompt only skips it.
        let optional = DraftRunner(vaniBinary: vani, keychainTimeout: 0.3, key: { nil }, decisionKey: hang)
        let ok = try XCTUnwrap(try JSONSerialization.jsonObject(with: optional.runJob(.suggest, input: Data("{}".utf8))) as? [String: Any])
        XCTAssertNotNil(ok["fields"])

        // A lookup that answers in time, or throws, passes straight through.
        XCTAssertEqual(try DraftRunner.bounded({ "k" }, seconds: 1), "k")
        XCTAssertThrowsError(try DraftRunner.bounded({ throw BankError("denied") }, seconds: 1))
    }

    func testHelpersDirectoryIgnoresARelativeArgv0() {
        // launchd starts the agent with argv[0] = the plist's relative BundleProgram.
        let exe = URL(fileURLWithPath: "/Applications/Vani Apply.app/Contents/Helpers/vani-apply-agent")
        XCTAssertEqual(VaniProcess.helpersDirectory(argv0: "Contents/Helpers/vani-apply-agent", executable: exe).path,
                       "/Applications/Vani Apply.app/Contents/Helpers")
        // Without a known executable it falls back to argv[0].
        XCTAssertEqual(VaniProcess.helpersDirectory(argv0: "/opt/x/vani-apply-host", executable: nil).path, "/opt/x")
        // The running test binary: an absolute folder, never "/Contents/Helpers".
        XCTAssertTrue(VaniProcess.helpersDirectory().path.hasPrefix("/"))
        XCTAssertNotEqual(VaniProcess.helpersDirectory().path, "/Contents/Helpers")
    }

    func testUnreachableAgentIsCodedAndFast() {
        let client = XPCAgentClient(serviceName: "\(AppGroup.identifier).no-such-service-\(UUID().uuidString)")
        let started = Date()
        let r = client.start(kind: "suggest", request: Data("{}".utf8))
        XCTAssertEqual(r["code"] as? String, "agent")
        XCTAssertLessThan(Date().timeIntervalSince(started), XPCAgentClient.callTimeout + 1)
    }

    /// start and result wait out a cold launchd hop. identity and reachable stay on the short budget.
    /// The hook records the wait these methods actually pass; nothing sleeps for 10s.
    func testJobHopWaitsAtLeastTenSecondsAndIdentityStaysAtFive() {
        XCTAssertEqual(XPCAgentClient.callTimeout, 5, "identity and reachable keep the 5s hop")
        XCTAssertGreaterThanOrEqual(XPCAgentClient.jobCallTimeout, 10, "start and result use the job budget")
        XCTAssertGreaterThan(XPCAgentClient.jobCallTimeout, XPCAgentClient.callTimeout)
        XCTAssertEqual(XPCAgentClient.ingestCallTimeout, JobsClient.ingestTimeout + 5, "ingest keeps its own budget")
        XCTAssertEqual(XPCAgentClient.timeout(for: .job), XPCAgentClient.jobCallTimeout)
        XCTAssertEqual(XPCAgentClient.timeout(for: .short), XPCAgentClient.callTimeout)
        XCTAssertEqual(XPCAgentClient.timeout(for: .ingest), XPCAgentClient.ingestCallTimeout)

        var seen: [TimeInterval] = []
        XPCAgentClient.replyWaitHook.wait = { _, timeout in
            seen.append(timeout)
            return .timedOut
        }
        defer { XPCAgentClient.replyWaitHook.wait = nil }
        let client = XPCAgentClient(serviceName: "\(AppGroup.identifier).budget-probe-\(UUID().uuidString)")
        let started = Date()
        XCTAssertEqual(client.start(kind: "suggest", request: Data("{}".utf8))["code"] as? String, "agent")
        XCTAssertEqual(client.result(job: "j")["code"] as? String, "agent")
        XCTAssertNil(client.identity())
        XCTAssertFalse(client.reachable())
        XCTAssertEqual(seen, [
            XPCAgentClient.jobCallTimeout,
            XPCAgentClient.jobCallTimeout,
            XPCAgentClient.callTimeout,
            XPCAgentClient.callTimeout,
        ])
        XCTAssertLessThan(Date().timeIntervalSince(started), 2, "the hook must not wait out either budget")
    }

    /// ingest stays on its own budget. find and mark stay on the short hop. The hook is cleared on the way out.
    func testIngestKeepsItsBudgetAndTheHookDoesNotLeak() {
        XCTAssertNil(XPCAgentClient.replyWaitHook.wait)
        var seen: [TimeInterval] = []
        XPCAgentClient.replyWaitHook.wait = { _, timeout in
            seen.append(timeout)
            return .timedOut
        }
        defer { XPCAgentClient.replyWaitHook.wait = nil }
        let client = XPCAgentClient(serviceName: "\(AppGroup.identifier).budget-probe-\(UUID().uuidString)")
        XCTAssertThrowsError(try client.ingest(payload: Data()))
        XCTAssertThrowsError(try client.find(url: "https://example.test/jobs/1"))
        XCTAssertThrowsError(try client.markApplied(key: "k"))
        XCTAssertEqual(client.start(kind: "suggest", request: Data("{}".utf8))["code"] as? String, "agent")
        XCTAssertEqual(seen, [
            XPCAgentClient.ingestCallTimeout,
            XPCAgentClient.callTimeout,
            XPCAgentClient.callTimeout,
            XPCAgentClient.jobCallTimeout,
        ])
        XCTAssertEqual(XPCAgentClient.ingestCallTimeout, JobsClient.ingestTimeout + 5)
        XCTAssertNotEqual(XPCAgentClient.ingestCallTimeout, XPCAgentClient.jobCallTimeout)
    }

    func testContactsXPCTimeoutsCoverDraftRunnerBudgets() {
        XCTAssertGreaterThan(ContactsOp.shortXPCSeconds, ContactsOp.shortTimeout)
        XCTAssertGreaterThan(ContactsOp.chooseXPCSeconds, ContactsOp.chooseTimeout)
        XCTAssertEqual(ContactsOp.xpcTimeout(for: ["op": "get", "key": "email"]), ContactsOp.shortXPCSeconds)
        XCTAssertEqual(ContactsOp.xpcTimeout(for: ["op": "put", "key": "email", "text": "a@example.test"]), ContactsOp.shortXPCSeconds)
        XCTAssertEqual(ContactsOp.xpcTimeout(for: ["op": "list"]), ContactsOp.shortXPCSeconds)
        XCTAssertEqual(ContactsOp.xpcTimeout(for: ["op": "import", "items": []]), ContactsOp.shortXPCSeconds)
        XCTAssertEqual(ContactsOp.xpcTimeout(for: ["op": "choose", "label": "Hobby", "kind": "text"]), ContactsOp.chooseXPCSeconds)

        var seen: [TimeInterval] = []
        XPCAgentClient.replyWaitHook.wait = { _, timeout in
            seen.append(timeout)
            return .timedOut
        }
        defer { XPCAgentClient.replyWaitHook.wait = nil }
        let client = XPCAgentClient(serviceName: "\(AppGroup.identifier).contacts-budget-\(UUID().uuidString)")
        let getReply = client.run(["op": "get", "key": "email"])
        let chooseReply = client.run(["op": "choose", "label": "Hobby", "kind": "text"])
        XCTAssertEqual(getReply["status"] as? String, "not_run")
        XCTAssertEqual(getReply["code"] as? String, "agent")
        XCTAssertEqual(getReply["failure_scope"] as? String, "host")
        XCTAssertEqual(chooseReply["status"] as? String, "not_run")
        XCTAssertEqual(chooseReply["code"] as? String, "agent")
        XCTAssertEqual(chooseReply["failure_scope"] as? String, "host")
        XCTAssertEqual(seen, [ContactsOp.shortXPCSeconds, ContactsOp.chooseXPCSeconds])
    }

    func testContactsOpValidatesPayloadsAndHandlesUnconfiguredJarvis() throws {
        // Adversarial / malformed payloads are rejected before invoking vani.
        let bad: [Data] = [
            Data(),
            Data("not json".utf8),
            Data("[]".utf8),
            Data(#"{"op":"delete","key":"email"}"#.utf8),
            Data(#"{"op":"get"}"#.utf8),
            Data(#"{"op":"get","key":""}"#.utf8),
            Data(#"{"op":"put","key":"email"}"#.utf8),
            Data(#"{"op":"put","key":"email","text":""}"#.utf8),
            Data(#"{"op":"choose","label":"","kind":"text"}"#.utf8),
            Data(#"{"op":"choose","label":"Hobby"}"#.utf8),
            Data(#"{"op":"import","items":"bad"}"#.utf8),
            Data(#"{"op":"import","items":[{"key":"","text":"x"}]}"#.utf8),
            Data(repeating: 0x20, count: ContactsOp.maxRequestBytes + 1),
        ]
        for (i, payload) in bad.enumerated() {
            XCTAssertNil(ContactsOp.validatedRequest(from: payload), "case \(i)")
        }

        // Valid payloads strip unexpected fields and keep allowed ones.
        let goodGet = try XCTUnwrap(ContactsOp.validatedRequest(from: Data(#"{"op":"get","key":"email","extra":"ignored"}"#.utf8)))
        XCTAssertEqual(goodGet["op"] as? String, "get")
        XCTAssertEqual(goodGet["key"] as? String, "email")
        XCTAssertNil(goodGet["extra"])

        let goodList = try XCTUnwrap(ContactsOp.validatedRequest(from: Data(#"{"op":"list"}"#.utf8)))
        XCTAssertEqual(goodList["op"] as? String, "list")

        // Unconfigured Jarvis returns code "unsupported" without invoking the runner.
        let dir = try tempDir(self)
        var runnerCalled = false
        let res = ContactsOp.agentReply(request: Data(#"{"op":"get","key":"email"}"#.utf8), storeDir: dir, environment: [:]) {
            runnerCalled = true
            return DraftRunner(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani"))
        }
        XCTAssertFalse(runnerCalled)
        XCTAssertNil(res.error)
        let obj = try XCTUnwrap(try JSONSerialization.jsonObject(with: try XCTUnwrap(res.reply)) as? [String: Any])
        XCTAssertEqual(obj["code"] as? String, "unsupported")
        XCTAssertEqual(obj["status"] as? String, "not_run")
        XCTAssertEqual(obj["failure_scope"] as? String, "host")

        // Broken jarvis.json returns code "unavailable" and jarvis_owns_contacts: true without invoking the runner.
        try Data(#"{"binary":"/nonexistent/jarvis","root":"/nonexistent"}"#.utf8)
            .write(to: dir.appendingPathComponent(JarvisLocation.fileName))
        let brokenRes = ContactsOp.agentReply(request: Data(#"{"op":"get","key":"email"}"#.utf8), storeDir: dir, environment: [:]) {
            runnerCalled = true
            return DraftRunner(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani"))
        }
        XCTAssertFalse(runnerCalled)
        XCTAssertNil(brokenRes.error)
        let brokenObj = try XCTUnwrap(try JSONSerialization.jsonObject(with: try XCTUnwrap(brokenRes.reply)) as? [String: Any])
        XCTAssertEqual(brokenObj["code"] as? String, "unavailable")
        XCTAssertEqual(brokenObj["status"] as? String, "not_run")
        XCTAssertEqual(brokenObj["failure_scope"] as? String, "host")
        XCTAssertEqual(brokenObj[jarvisOwnsContactsKey] as? Bool, true)
    }

    func testDraftRunnerContactsFailureScopeAndStdoutPreservation() throws {
        let dir = try tempDir(self)
        let jarvisBin = dir.appendingPathComponent("jarvis")
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: jarvisBin)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: jarvisBin.path)
        let jarvisRoot = dir.appendingPathComponent("jarvis-root")
        try FileManager.default.createDirectory(at: jarvisRoot, withIntermediateDirectories: true)
        let validJarvis = JarvisLocation(binary: jarvisBin.path, root: jarvisRoot.path)

        // 1. Unconfigured Jarvis returns failure_scope "host".
        let badJarvis = JarvisLocation(binary: "/nonexistent/jarvis", root: "/nonexistent/root")
        let dummyRunner = DraftRunner(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani"), keys: .noKey, decisionKey: { nil })
        let unconfigured = dummyRunner.contacts(["op": "choose", "label": "Hobby", "kind": "text"], jarvis: badJarvis)
        XCTAssertEqual(unconfigured["status"] as? String, "not_run")
        XCTAssertEqual(unconfigured["failure_scope"] as? String, "host")

        // 2. Timeout on choose with valid Jarvis returns failure_scope "model"; timeout on get returns "host".
        let slowVani = dir.appendingPathComponent("vani-slow")
        try Data("#!/bin/sh\nsleep 5\n".utf8).write(to: slowVani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: slowVani.path)
        let slowRunner = DraftRunner(vaniBinary: slowVani, keys: .noKey, decisionKey: { nil })

        let chooseTimeout = slowRunner.contacts(["op": "choose", "label": "Hobby", "kind": "text"], jarvis: validJarvis, timeout: 0.2)
        XCTAssertEqual(chooseTimeout["status"] as? String, "not_run")
        XCTAssertEqual(chooseTimeout["code"] as? String, "timeout")
        XCTAssertEqual(chooseTimeout["failure_scope"] as? String, "model")

        let getTimeout = slowRunner.contacts(["op": "get", "key": "email"], jarvis: validJarvis, timeout: 0.2)
        XCTAssertEqual(getTimeout["status"] as? String, "not_run")
        XCTAssertEqual(getTimeout["code"] as? String, "timeout")
        XCTAssertEqual(getTimeout["failure_scope"] as? String, "host")

        // 3. Stdout JSON from Go preserves its failure_scope untouched.
        let modelVani = dir.appendingPathComponent("vani-model-notrun")
        try Data("#!/bin/sh\nprintf '%s' '{\"status\":\"not_run\",\"detail\":\"decision\",\"note\":\"the check did not run\",\"failure_scope\":\"model\"}'\n".utf8)
            .write(to: modelVani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: modelVani.path)
        let modelRunner = DraftRunner(vaniBinary: modelVani, keys: .noKey, decisionKey: { nil })
        let preserved = modelRunner.contacts(["op": "choose", "label": "Hobby", "kind": "text"], jarvis: validJarvis, timeout: 2)
        XCTAssertEqual(preserved["status"] as? String, "not_run")
        XCTAssertEqual(preserved["detail"] as? String, "decision")
        XCTAssertEqual(preserved["failure_scope"] as? String, "model")

        // 4. Non-JSON stdout falls back to failure_scope "host".
        let garbledVani = dir.appendingPathComponent("vani-garbled")
        try Data("#!/bin/sh\nprintf 'not-json'\n".utf8).write(to: garbledVani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: garbledVani.path)
        let garbledRunner = DraftRunner(vaniBinary: garbledVani, keys: .noKey, decisionKey: { nil })
        let garbled = garbledRunner.contacts(["op": "choose", "label": "Hobby", "kind": "text"], jarvis: validJarvis, timeout: 2)
        XCTAssertEqual(garbled["status"] as? String, "not_run")
        XCTAssertEqual(garbled["failure_scope"] as? String, "host")
    }
}
