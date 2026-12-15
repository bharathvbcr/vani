import Foundation
import XCTest
@testable import VaniApplyKit

/// An agent whose calls can be held at a gate, as a `vani jobs find` under load holds the XPC hop. A held call
/// waits at most `hold` seconds, so code that runs requests one after another fails here instead of hanging.
private final class GatedAgent: AgentClient, JobsBackend, SimilarBackend, ContactsRunning, @unchecked Sendable {
    enum Call: String { case find, mark, ingest, similar, start, result, contacts, contactsChoose }

    let hold: TimeInterval
    private let lock = NSLock()
    private var held: Set<Call> = []
    private var gates: [Call: DispatchSemaphore] = [:]
    private var started: [Call: Int] = [:]
    private var finished: [Call: Int] = [:]
    private var lookupsNow = 0
    private(set) var maxLookupsAtOnce = 0
    var lookupWork: TimeInterval = 0
    var findFails = false

    init(hold: TimeInterval = 10, holding: Set<Call> = []) {
        self.hold = hold
        held = holding
        for c in [Call.find, .mark, .ingest, .similar, .start, .result, .contacts, .contactsChoose] { gates[c] = DispatchSemaphore(value: 0) }
    }

    func release(_ c: Call, times: Int = 1) { for _ in 0..<times { gates[c]!.signal() } }
    func started(_ c: Call) -> Int { lock.withLock { started[c] ?? 0 } }
    func finished(_ c: Call) -> Int { lock.withLock { finished[c] ?? 0 } }
    var maxLookups: Int { lock.withLock { maxLookupsAtOnce } }

    private func run<T>(_ c: Call, _ body: () throws -> T) rethrows -> T {
        let lookup = c == .find || c == .mark
        let isHeld = lock.withLock { () -> Bool in
            started[c, default: 0] += 1
            if lookup { lookupsNow += 1; maxLookupsAtOnce = max(maxLookupsAtOnce, lookupsNow) }
            return held.contains(c)
        }
        defer {
            lock.withLock {
                finished[c, default: 0] += 1
                if lookup { lookupsNow -= 1 }
            }
        }
        if isHeld { _ = gates[c]!.wait(timeout: .now() + hold) }
        if lookup && lookupWork > 0 { Thread.sleep(forTimeInterval: lookupWork) }
        return try body()
    }

    func find(url: String) throws -> JobMatch {
        try run(.find) { throw BankError(findFails ? "the agent is not running" : "no tracked posting") }
    }
    func markApplied(key: String) throws { run(.mark) {} }
    func ingest(payload: Data) throws -> Data { run(.ingest) { Data(#"{"queued":0}"#.utf8) } }
    func similar(_ request: SimilarOp.Request) -> [String: Any] { run(.similar) { SimilarOp.unavailable("fake") } }
    func start(kind: String, request: Data) -> [String: Any] { run(.start) { ["job": "j1"] } }
    func result(job: String) -> [String: Any] { run(.result) { ["pending": true] } }
    func run(_ request: [String: Any]) -> [String: Any] {
        let call: Call = (request["op"] as? String) == "choose" ? .contactsChoose : .contacts
        return run(call) { ["key": "email", "text": "synthetic@example.test"] }
    }
}

/// Every reply, by the caller's request number.
private final class Replies: @unchecked Sendable {
    private let lock = NSLock()
    private var by: [Int: [[String: Any]]] = [:]
    func add(_ id: Int, _ r: [String: Any]) { lock.withLock { by[id, default: []].append(r) } }
    func count(_ id: Int) -> Int { lock.withLock { by[id]?.count ?? 0 } }
    func first(_ id: Int) -> [String: Any]? { lock.withLock { by[id]?.first } }
    var total: Int { lock.withLock { by.values.reduce(0) { $0 + $1.count } } }
}

/// How many calls were inside at once, at most.
private final class Overlap: @unchecked Sendable {
    private let lock = NSLock()
    private var now = 0
    private var peak = 0
    func enter() { lock.withLock { now += 1; peak = max(peak, now) } }
    func leave() { lock.withLock { now -= 1 } }
    var most: Int { lock.withLock { peak } }
}

private let findURL = "https://boards.greenhouse.io/acme/jobs/1"
private var find: [String: Any] { ["op": "jobFind", "url": findURL] }
private var mark: [String: Any] { ["op": "jobMark", "key": "gh:acme:1"] }
private var similar: [String: Any] { ["op": "similar", "texts": ["Why us?", "Why this company?"], "split": 1, "private": false, "min_cos": 0.9] }
private var jobStart: [String: Any] { ["op": "jobStart", "kind": "suggest",
                                        "request": ["fields": [["id": "q1", "label": "Why us?", "kind": "textarea"]]]] }
private var jobResult: [String: Any] { ["op": "jobResult", "job": "j1"] }
private var ingest: [String: Any] { ["op": "jobsIngest", "page": ["url": "https://careers.acme.com/search"],
                                      "jobs": [["title": "Engineer", "url": "https://careers.acme.com/jobs/1"]]] }
private var contactsGet: [String: Any] { ["op": "contacts", "request": ["op": "get", "key": "email"]] }
private var contactsChoose: [String: Any] { ["op": "contacts", "request": ["op": "choose", "label": "Hobby", "kind": "text"]] }

final class NativeLanesTests: XCTestCase {
    private func lanes(_ store: BankStore, _ agent: GatedAgent, limits: [NativeLanes.Lane: Int] = [:],
                       maxWaits: [NativeLanes.Lane: TimeInterval] = [:]) -> NativeLanes {
        NativeLanes(limits: limits, maxWaits: maxWaits) {
            NativeProtocol.handle($0, store: store, source: .safari, agent: agent, jobs: agent, similar: agent, contacts: agent)
        }
    }

    /// The request as the extension's JSON decodes, the way Safari hands it over.
    private func wire(_ request: [String: Any]) throws -> Any {
        try JSONSerialization.jsonObject(with: JSONSerialization.data(withJSONObject: request))
    }

    /// Polls until `done` or `seconds` pass; true when it came true.
    private func eventually(_ seconds: TimeInterval = 10, _ done: () -> Bool) -> Bool {
        let deadline = Date().addingTimeInterval(seconds)
        while !done() {
            if Date() > deadline { return false }
            Thread.sleep(forTimeInterval: 0.01)
        }
        return true
    }

    // MARK: no bank op waits behind the agent

    func testABankReadIsAnsweredWhileAJobFindIsHeld() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.find])
        let l = lanes(store, agent)
        let replies = Replies()
        // One thread, in this order, as Safari delivers them.
        l.submit(find) { replies.add(0, $0) }
        l.submit(["op": "get"]) { replies.add(1, $0) }
        l.submit(["op": "ping"]) { replies.add(2, $0) }
        XCTAssertEqual(agent.finished(.find), 0, "the find was still held when the bank ops were sent")
        XCTAssertEqual(replies.count(1), 1, "get is answered before submit returns")
        XCTAssertEqual(replies.first(1)?["rev"] as? Int, 0, "\(String(describing: replies.first(1)))")
        XCTAssertEqual(replies.first(2)?["ok"] as? Bool, true)
        XCTAssertEqual(replies.count(0), 0)
        agent.release(.find)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
        XCTAssertEqual(replies.first(0)?["code"] as? String, "jobs", "\(String(describing: replies.first(0)))")
    }

    func testAHeldLookupDelaysNoFillPathOp() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.find])
        let l = lanes(store, agent)
        let replies = Replies()
        l.submit(find) { replies.add(0, $0) }
        l.submit(similar) { replies.add(1, $0) }
        l.submit(jobStart) { replies.add(2, $0) }
        l.submit(jobResult) { replies.add(3, $0) }
        XCTAssertTrue(eventually(agent.hold - 0.5) { replies.count(1) == 1 && replies.count(2) == 1 && replies.count(3) == 1 },
                      "similar, jobStart and jobResult answered while the find was held")
        XCTAssertEqual(agent.finished(.find), 0)
        XCTAssertEqual(replies.first(1)?["available"] as? Bool, false)
        XCTAssertEqual(replies.first(2)?["job"] as? String, "j1")
        XCTAssertEqual(replies.first(3)?["pending"] as? Bool, true)
        agent.release(.find)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
    }

    func testAHeldIngestDelaysNoLookupFillOrBankOp() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.ingest])
        let l = lanes(store, agent)
        let replies = Replies()
        l.submit(ingest) { replies.add(0, $0) }
        l.submit(mark) { replies.add(1, $0) }
        l.submit(similar) { replies.add(2, $0) }
        l.submit(["op": "get"]) { replies.add(3, $0) }
        XCTAssertEqual(replies.count(3), 1)
        XCTAssertTrue(eventually(agent.hold - 0.5) { replies.count(1) == 1 && replies.count(2) == 1 })
        XCTAssertEqual(agent.finished(.ingest), 0)
        XCTAssertEqual(replies.first(1)?["ok"] as? Bool, true, "\(String(describing: replies.first(1)))")
        agent.release(.ingest)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
        XCTAssertEqual(replies.first(0)?["queued"] as? Int, 0, "\(String(describing: replies.first(0)))")
    }

    func testAHeldSimilarDelaysNoJobStartOrPoll() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.similar])
        let l = lanes(store, agent)
        let replies = Replies()
        l.submit(similar) { replies.add(0, $0) }
        l.submit(jobStart) { replies.add(1, $0) }
        l.submit(jobResult) { replies.add(2, $0) }
        XCTAssertTrue(eventually(agent.hold - 1) { replies.count(1) == 1 && replies.count(2) == 1 })
        XCTAssertEqual(agent.finished(.similar), 0)
        agent.release(.similar)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
    }

    func testLateRepliesGoToTheReplyQueueAndStoreRepliesStayOnTheCallersThread() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.find])
        let key = DispatchSpecificKey<Bool>()
        let main = DispatchQueue(label: "test.main")
        main.setSpecific(key: key, value: true)
        let l = NativeLanes(maxWaits: [.lookup: 0.2], replyQueue: main) {
            NativeProtocol.handle($0, store: store, source: .safari, agent: agent, jobs: agent, similar: agent, contacts: agent)
        }
        let replies = Replies()
        let onMain = Overlap()
        // As the appex: requests are submitted on the reply queue, and a store reply is completed inline there.
        main.sync {
            l.submit(find) { r in if DispatchQueue.getSpecific(key: key) == true { onMain.enter() }; replies.add(0, r) }
            l.submit(mark) { r in if DispatchQueue.getSpecific(key: key) == true { onMain.enter() }; replies.add(1, r) }
            l.submit(["op": "get"]) { r in replies.add(2, r) }
            XCTAssertEqual(replies.count(2), 1, "a store reply is inline, while the reply queue is busy with this very block")
        }
        Thread.sleep(forTimeInterval: 0.5)
        agent.release(.find)
        XCTAssertTrue(eventually { replies.count(0) == 1 && replies.count(1) == 1 })
        XCTAssertEqual(onMain.most, 2, "the find's reply and the stale mark's reply both ran on the reply queue")
        XCTAssertEqual(replies.first(1)?["code"] as? String, "busy")
    }

    func testAHeldContactsOpDelaysNoStoreOrOtherLaneOp() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.contactsChoose])
        let l = lanes(store, agent)
        let replies = Replies()
        l.submit(contactsChoose) { replies.add(0, $0) }
        l.submit(["op": "get"]) { replies.add(1, $0) }
        l.submit(["op": "ping"]) { replies.add(2, $0) }
        l.submit(jobStart) { replies.add(3, $0) }
        XCTAssertEqual(agent.finished(.contactsChoose), 0, "the contacts choose op was still held when store ops ran")
        XCTAssertEqual(replies.count(1), 1, "get is answered inline before submit returns")
        XCTAssertEqual(replies.first(1)?["rev"] as? Int, 0)
        XCTAssertEqual(replies.first(2)?["ok"] as? Bool, true)
        XCTAssertEqual(replies.count(0), 0)
        XCTAssertTrue(eventually(agent.hold - 0.5) { replies.count(3) == 1 })
        XCTAssertEqual(replies.first(3)?["job"] as? String, "j1")
        agent.release(.contactsChoose)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
        XCTAssertEqual(replies.first(0)?["text"] as? String, "synthetic@example.test")
    }

    func testShortContactsOpDoesNotWaitBehindChoose() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.contactsChoose])
        let l = lanes(store, agent)
        let replies = Replies()
        l.submit(contactsChoose) { replies.add(0, $0) }
        l.submit(contactsGet) { replies.add(1, $0) }
        XCTAssertTrue(eventually(agent.hold - 0.5) { replies.count(1) == 1 },
                      "short contacts get answered while choose was still held")
        XCTAssertEqual(agent.finished(.contactsChoose), 0)
        XCTAssertEqual(replies.count(0), 0)
        XCTAssertEqual(replies.first(1)?["text"] as? String, "synthetic@example.test")
        agent.release(.contactsChoose)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
    }

    func testShortContactsOpPastItsShortWaitLimitIsAnsweredBusyAndNeverRuns() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.contacts])
        let l = lanes(store, agent, maxWaits: [.contacts: 0.2])
        let replies = Replies()
        l.submit(contactsGet) { replies.add(0, $0) }
        l.submit(contactsGet) { replies.add(1, $0) }
        Thread.sleep(forTimeInterval: 0.4)
        agent.release(.contacts)
        XCTAssertTrue(eventually { replies.count(0) == 1 && replies.count(1) == 1 })
        XCTAssertEqual(replies.first(1)?["code"] as? String, "busy", "\(String(describing: replies.first(1)))")
        XCTAssertEqual(agent.started(.contacts), 1, "a stale short contacts op never reached the agent")
        XCTAssertEqual(NativeLanes.defaultMaxWaits[.contacts], 15)
        XCTAssertEqual(NativeLanes.defaultMaxWaits[.contactsChoose], 45)
    }

    func testAContactsOpPastTheCapIsAnsweredBusyAndNeverRuns() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.contacts])
        let l = lanes(store, agent, limits: [.contacts: 2])
        let replies = Replies()
        l.submit(contactsGet) { replies.add(0, $0) }
        l.submit(contactsGet) { replies.add(1, $0) }
        l.submit(contactsGet) { replies.add(2, $0) }
        let busy = try XCTUnwrap(replies.first(2), "the third contacts op is refused before submit returns")
        XCTAssertEqual(busy["code"] as? String, "busy")
        agent.release(.contacts, times: 2)
        XCTAssertTrue(eventually { replies.count(0) == 1 && replies.count(1) == 1 })
        XCTAssertEqual(agent.started(.contacts), 2, "the refused contacts op never reached the agent")
    }

    func testOpensAndDraftsStayInOrderWithTheResumeFiles() throws {
        let store = BankStore(directory: try tempDir(self))
        let opened = Replies()
        let caller = pthread_mach_thread_np(pthread_self())
        let l = NativeLanes { request in
            NativeProtocol.handle(request, store: store, source: .safari, openResume: { url in
                opened.add(pthread_mach_thread_np(pthread_self()) == caller ? 1 : 0, ["path": url.path])
                return true
            })
        }
        let replies = Replies()
        let job = "https://boards.greenhouse.io/acme/jobs/1"
        let pdf = Data("%PDF-1.4\n%%EOF\n".utf8).base64EncodedString()
        l.submit(["op": "resumePut", "key": job, "name": "Resume.pdf", "pdf": pdf]) { replies.add(0, $0) }
        l.submit(["op": "resumeOpen", "key": job]) { replies.add(1, $0) }
        l.submit(["op": "resumeDelete", "key": job]) { replies.add(2, $0) }
        l.submit(["op": "resumeOpen", "key": job]) { replies.add(3, $0) }
        l.submit(["op": "draft", "request": ["question": "Why us?"]]) { replies.add(4, $0) }
        XCTAssertEqual(replies.total, 5, "each was answered before its submit returned")
        XCTAssertEqual(replies.first(0)?["ok"] as? Bool, true, "\(String(describing: replies.first(0)))")
        XCTAssertEqual(replies.first(1)?["ok"] as? Bool, true, "the open after the put saw the resume")
        XCTAssertEqual(replies.first(2)?["removed"] as? Bool, true)
        XCTAssertEqual(replies.first(3)?["found"] as? Bool, false, "the open after the delete did not")
        XCTAssertEqual(opened.count(1), 1, "Preview was asked once, on the submitting thread")
        XCTAssertEqual(opened.count(0), 0)
        XCTAssertEqual(replies.first(4)?["code"] as? String, "unsupported")
    }

    // MARK: lookups stay one at a time

    func testJobFindAndJobMarkNeverOverlap() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent()
        agent.lookupWork = 0.02
        let l = lanes(store, agent, limits: [.lookup: 100])
        let replies = Replies()
        DispatchQueue.concurrentPerform(iterations: 24) { i in
            l.submit(i % 2 == 0 ? find : mark) { replies.add(i, $0) }
        }
        XCTAssertTrue(eventually { replies.total == 24 })
        XCTAssertEqual(agent.started(.find) + agent.started(.mark), 24)
        XCTAssertEqual(agent.maxLookups, 1, "two lookups ran at once")
    }

    // MARK: the store lane keeps its order

    func testStoreOpsKeepTheirOrderAroundHeldAgentOps() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.find, .similar])
        let l = lanes(store, agent)
        let replies = Replies()
        l.submit(try wire(["op": "put", "baseRev": 0, "bank": bankJSON([answerJSON("aa")])])) { replies.add(0, $0) }
        l.submit(find) { replies.add(100, $0) }
        l.submit(try wire(["op": "patch", "baseRev": 1, "upsert": [answerJSON("bb")]])) { replies.add(1, $0) }
        l.submit(similar) { replies.add(101, $0) }
        l.submit(["op": "get"]) { replies.add(2, $0) }
        l.submit(try wire(["op": "put", "baseRev": 1, "bank": bankJSON([answerJSON("cc")])])) { replies.add(3, $0) }
        XCTAssertEqual(replies.first(0)?["rev"] as? Int, 1, "\(String(describing: replies.first(0)))")
        XCTAssertEqual(replies.first(1)?["rev"] as? Int, 2, "\(String(describing: replies.first(1)))")
        let got = try XCTUnwrap(replies.first(2))
        XCTAssertEqual(got["rev"] as? Int, 2)
        XCTAssertEqual(Set(((got["bank"] as? [String: Any])?["answers"] as? [String: Any])?.keys ?? [:].keys), ["aa", "bb"])
        XCTAssertEqual(replies.first(3)?["conflict"] as? Bool, true, "a put on a stale rev after the patch conflicts")
        agent.release(.find)
        agent.release(.similar)
        XCTAssertTrue(eventually { replies.count(100) == 1 && replies.count(101) == 1 })
    }

    /// As in the appex: a fresh BankStore (and SQLite mirror connection) for every request, on whichever lane
    /// thread runs it, while jobStart logs from the jobs lane and the store lane writes.
    func testAStorePerRequestStaysConsistentAcrossLanes() throws {
        let dir = try tempDir(self)
        let agent = GatedAgent()
        let l = NativeLanes(limits: [.jobs: 1000, .lookup: 1000]) { request in
            NativeProtocol.handle(request, store: BankStore(directory: dir), source: .safari, agent: agent, jobs: agent, similar: agent, contacts: agent)
        }
        let n = 90
        let replies = Replies()
        let all = expectation(description: "every reply")
        all.expectedFulfillmentCount = n
        all.assertForOverFulfill = true
        DispatchQueue.concurrentPerform(iterations: n) { i in
            let req: [String: Any]
            switch i % 3 {
            case 0: req = ["op": "patch", "upsert": [answerJSON("k\(i)")]]
            case 1: req = ["op": "get"]
            default: req = i % 2 == 0 ? jobStart : find
            }
            l.submit(req) { replies.add(i, $0); all.fulfill() }
        }
        wait(for: [all], timeout: 60)
        var starts = 0
        for i in 0..<n {
            let r = try XCTUnwrap(replies.first(i))
            switch i % 3 {
            case 0, 1: XCTAssertNotNil(r["rev"] as? Int, "request \(i): \(r)")
            default:
                if i % 2 == 0 { XCTAssertEqual(r["job"] as? String, "j1", "\(r)"); starts += 1 } else { XCTAssertEqual(r["code"] as? String, "jobs", "\(r)") }
            }
        }
        let store = BankStore(directory: dir)
        let snap = try store.read()
        XCTAssertEqual(snap.rev, n / 3)
        XCTAssertEqual(snap.bank.answers.count, n / 3)
        let logged = try String(contentsOf: dir.appendingPathComponent("activity.jsonl"), encoding: .utf8)
            .split(separator: "\n").filter { $0.contains("\"started\"") }.count
        XCTAssertEqual(logged, starts, "every jobStart was logged once")
    }

    func testConcurrentStoreOpsRunOneAtATime() throws {
        let store = BankStore(directory: try tempDir(self))
        let overlap = Overlap()
        let l = NativeLanes { request in
            overlap.enter()
            defer { overlap.leave() }
            return NativeProtocol.handle(request, store: store, source: .safari)
        }
        let replies = Replies()
        DispatchQueue.concurrentPerform(iterations: 32) { i in
            l.submit(["op": "patch", "upsert": [answerJSON("k\(i)")]]) { replies.add(i, $0) }
        }
        XCTAssertEqual(replies.total, 32, "every store op is answered before its submit returns")
        let revs = (0..<32).compactMap { replies.first($0)?["rev"] as? Int }
        XCTAssertEqual(Set(revs), Set(1...32), "each patch saw the one before it")
        XCTAssertEqual(overlap.most, 1)
        XCTAssertEqual(try store.read().rev, 32)
    }

    // MARK: bounded lanes

    func testALookupPastTheCapIsAnsweredBusyAndNeverRuns() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.find])
        let l = lanes(store, agent, limits: [.lookup: 2])
        let replies = Replies()
        l.submit(find) { replies.add(0, $0) }
        l.submit(find) { replies.add(1, $0) }
        l.submit(find) { replies.add(2, $0) }
        let busy = try XCTUnwrap(replies.first(2), "the third find is refused before submit returns")
        XCTAssertEqual(busy["code"] as? String, "busy")
        XCTAssertFalse((busy["error"] as? String ?? "").isEmpty)
        XCTAssertEqual(replies.count(0) + replies.count(1), 0)
        agent.release(.find, times: 2)
        XCTAssertTrue(eventually { replies.count(0) == 1 && replies.count(1) == 1 })
        XCTAssertEqual(agent.started(.find), 2, "the refused find never reached the agent")
        // Room again once the lane drains.
        l.submit(find) { replies.add(3, $0) }
        agent.release(.find)
        XCTAssertTrue(eventually { replies.count(3) == 1 })
        XCTAssertEqual(replies.first(3)?["code"] as? String, "jobs")
    }

    func testALookupThatWaitedPastItsDeadlineIsAnsweredBusyAndNeverRuns() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.find])
        let l = lanes(store, agent, maxWaits: [.lookup: 0.2])
        let replies = Replies()
        l.submit(find) { replies.add(0, $0) }
        l.submit(mark) { replies.add(1, $0) }
        Thread.sleep(forTimeInterval: 0.5)
        agent.release(.find)
        XCTAssertTrue(eventually { replies.count(0) == 1 && replies.count(1) == 1 })
        XCTAssertEqual(replies.first(1)?["code"] as? String, "busy", "\(String(describing: replies.first(1)))")
        XCTAssertEqual(agent.started(.mark), 0, "a mark whose caller had given up was not recorded")
        // A request that did not wait that long still runs.
        l.submit(mark) { replies.add(2, $0) }
        XCTAssertTrue(eventually { replies.count(2) == 1 })
        XCTAssertEqual(replies.first(2)?["ok"] as? Bool, true)
    }

    func testASimilarPastTheCapReadsAsNotRun() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent(holding: [.similar])
        let l = lanes(store, agent, limits: [.similar: 1])
        let replies = Replies()
        l.submit(similar) { replies.add(0, $0) }
        l.submit(similar) { replies.add(1, $0) }
        XCTAssertEqual(replies.first(1)?["code"] as? String, "busy")
        XCTAssertNil(replies.first(1)?["available"], "never a reading: the extension's parseSimilar reads an error as down")
        agent.release(.similar)
        XCTAssertTrue(eventually { replies.count(0) == 1 })
    }

    func testAStoreOpPastTheCapIsAnsweredBusy() throws {
        let store = BankStore(directory: try tempDir(self))
        let gate = DispatchSemaphore(value: 0)
        let entered = DispatchSemaphore(value: 0)
        let l = NativeLanes(limits: [.store: 1]) { request in
            if (request as? [String: Any])?["op"] as? String == "ping" { entered.signal(); _ = gate.wait(timeout: .now() + 5) }
            return NativeProtocol.handle(request, store: store, source: .safari)
        }
        let replies = Replies()
        let other = Thread { l.submit(["op": "ping"]) { replies.add(0, $0) } }
        other.start()
        XCTAssertEqual(entered.wait(timeout: .now() + 5), .success)
        l.submit(["op": "get"]) { replies.add(1, $0) }
        XCTAssertEqual(replies.first(1)?["code"] as? String, "busy")
        gate.signal()
        XCTAssertTrue(eventually { replies.count(0) == 1 })
        XCTAssertEqual(replies.first(0)?["ok"] as? Bool, true)
        l.submit(["op": "get"]) { replies.add(2, $0) }
        XCTAssertEqual(replies.first(2)?["rev"] as? Int, 0)
    }

    // MARK: exactly one reply

    func testEveryRequestIsAnsweredExactlyOnce() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = GatedAgent()
        agent.findFails = true // the agent is down for lookups
        agent.lookupWork = 0.005
        let l = lanes(store, agent)
        let odd: [Any] = [42, NSNull(), [String: Any](), ["op": 7], ["op": ""], ["op": "nope"], ["op": "jobFind", "url": "javascript:x"],
                          ["op": "similar", "texts": []], ["op": "jobResult"], ["op": "draft", "request": ["question": "q"]],
                          ["op": "contacts", "request": ["op": "list"]], ["op": "resumeOpenData", "name": "x.pdf", "pdf": "AA=="],
                          ["op": "get"], ["op": "get"], find, mark, similar, jobStart, jobResult, ingest]
        let n = 400
        let all = expectation(description: "every reply")
        all.expectedFulfillmentCount = n
        all.assertForOverFulfill = true
        let replies = Replies()
        DispatchQueue.concurrentPerform(iterations: n) { i in
            l.submit(odd[i % odd.count]) { r in replies.add(i, r); all.fulfill() }
        }
        wait(for: [all], timeout: 30)
        // A second reply would arrive after the first; give a straggler time to show itself.
        Thread.sleep(forTimeInterval: 0.2)
        XCTAssertEqual(replies.total, n)
        for i in 0..<n { XCTAssertEqual(replies.count(i), 1, "request \(i)") }
        let busy = (0..<n).filter { replies.first($0)?["code"] as? String == "busy" }.count
        XCTAssertGreaterThan(n - busy, 0)
        XCTAssertEqual(agent.maxLookups, 1)
        for i in 0..<n where (odd[i % odd.count] as? [String: Any])?["op"] as? String == "jobFind" {
            let code = replies.first(i)?["code"] as? String
            XCTAssertTrue(code == "jobs" || code == "busy" || code == "bad_request", "\(String(describing: replies.first(i)))")
        }
    }

    func testAnUnreachableAgentHoldsNoBankOp() throws {
        let store = BankStore(directory: try tempDir(self))
        let agent = XPCAgentClient(serviceName: "\(AppGroup.identifier).no-such-service-\(UUID().uuidString)")
        let l = NativeLanes {
            NativeProtocol.handle($0, store: store, source: .safari, agent: agent, jobs: agent, similar: agent, contacts: agent)
        }
        let replies = Replies()
        l.submit(find) { replies.add(0, $0) }
        l.submit(["op": "get"]) { replies.add(1, $0) }
        XCTAssertEqual(replies.first(1)?["rev"] as? Int, 0)
        XCTAssertTrue(eventually(2 * XPCAgentClient.callTimeout + 1) { replies.count(0) == 1 })
        XCTAssertEqual(replies.first(0)?["code"] as? String, "jobs")
    }

    // MARK: the lane table

    func testEachOpHasTheLaneItWaitsIn() {
        let table: [NativeLanes.Lane: [String]] = [
            .store: ["ping", "get", "getChunk", "put", "patch", "resumePut", "resumeGet", "resumeInfo",
                     "resumeDelete", "resumeRecent", "resumeUseRecent", "coverGet", "coverInfo", "resumeOpen", "resumeOpenData",
                     "coverOpen", "draft", "unknownOp", ""],
            .telemetry: ["log", "fillReport"],
            .lookup: ["jobFind", "jobMark"],
            .jobs: ["jobStart", "jobResult"],
            .similar: ["similar"],
            .ingest: ["jobsIngest"],
            .contacts: ["contacts"],
        ]
        for (lane, ops) in table {
            for op in ops { XCTAssertEqual(NativeLanes.lane(for: ["op": op]), lane, op) }
        }
        XCTAssertEqual(NativeLanes.lane(for: contactsGet), .contacts)
        XCTAssertEqual(NativeLanes.lane(for: ["op": "contacts", "request": ["op": "list"]]), .contacts)
        XCTAssertEqual(NativeLanes.lane(for: ["op": "contacts", "request": ["op": "put", "key": "email", "text": "synthetic@example.test"]]), .contacts)
        XCTAssertEqual(NativeLanes.lane(for: ["op": "contacts", "request": ["op": "import", "items": []]]), .contacts)
        XCTAssertEqual(NativeLanes.lane(for: contactsChoose), .contactsChoose)
        for odd: Any in [42, NSNull(), [String: Any](), ["op": 7], ["jobFind"]] {
            XCTAssertEqual(NativeLanes.lane(for: odd), .store, "\(odd)")
        }
        for lane in NativeLanes.Lane.allCases { XCTAssertNotNil(NativeLanes.defaultLimits[lane], lane.rawValue) }
    }

    // MARK: jobs wait cap and split async Preview opens

    func testJobsLaneWaitCapPlusXPCTimeoutStaysBelowExtensionBudget() {
        let jobsWait = NativeLanes.defaultMaxWaits[.jobs]
        XCTAssertEqual(jobsWait, 4)
        XCTAssertLessThan((jobsWait ?? 0) + XPCAgentClient.jobCallTimeout, 15,
                          "Safari .jobs queue wait plus 10 s XPC timeout must stay under the 15 s extension budget")
    }

    func testSplitPreviewOpenPreservesResumeOrderingWithoutBlockingStore() throws {
        let store = BankStore(directory: try tempDir(self))
        let gate = DispatchSemaphore(value: 0)
        let openStarted = DispatchSemaphore(value: 0)
        let openedURLs = Replies()
        let key = DispatchSpecificKey<Bool>()
        let main = DispatchQueue(label: "test.safari.main")
        main.setSpecific(key: key, value: true)
        let onMain = Overlap()

        let l = NativeLanes(
            replyQueue: main,
            openResume: { url, done in
                openedURLs.add(0, ["path": url.path])
                openStarted.signal()
                DispatchQueue.global().async {
                    _ = gate.wait(timeout: .now() + 10)
                    done(true)
                }
            },
            prepare: { request in
                NativeProtocol.prepare(request, store: store, source: .safari, canOpenResume: true)
            }
        )

        let replies = Replies()
        let job = "https://boards.greenhouse.io/acme/jobs/1"
        let pdfBytes = Data("%PDF-1.4\n%first\n%%EOF\n".utf8)
        let pdf = pdfBytes.base64EncodedString()

        // Submit resumePut -> resumeOpen -> resumeDelete -> resumeOpen -> get in order.
        l.submit(["op": "resumePut", "key": job, "name": "Resume.pdf", "pdf": pdf]) { replies.add(0, $0) }
        l.submit(["op": "resumeOpen", "key": job]) { r in
            if DispatchQueue.getSpecific(key: key) == true { onMain.enter() }
            replies.add(1, r)
        }
        XCTAssertEqual(openStarted.wait(timeout: .now() + 5), .success)
        // Preview launch is still held, yet resumeDelete, second resumeOpen, and bank get must complete immediately on .store.
        XCTAssertEqual(replies.count(1), 0, "first resumeOpen is still waiting on async Preview launch")
        l.submit(["op": "resumeDelete", "key": job]) { replies.add(2, $0) }
        l.submit(["op": "resumeOpen", "key": job]) { replies.add(3, $0) }
        l.submit(["op": "get"]) { replies.add(4, $0) }

        XCTAssertEqual(replies.first(0)?["ok"] as? Bool, true)
        XCTAssertEqual(replies.first(2)?["removed"] as? Bool, true, "resumeDelete was not blocked by slow Preview launch")
        XCTAssertEqual(replies.first(3)?["found"] as? Bool, false, "resumeOpen after resumeDelete saw the deleted state")
        XCTAssertEqual(replies.first(4)?["rev"] as? Int, 0, "bank get was not blocked by slow Preview launch")

        // The temp copy written before resumeDelete still holds the exact PDF bytes from resumePut.
        let tempPath = try XCTUnwrap(openedURLs.first(0)?["path"] as? String)
        XCTAssertEqual(try Data(contentsOf: URL(fileURLWithPath: tempPath)), pdfBytes)

        // Release the slow Preview launch and verify completion arrives once on the main reply queue.
        gate.signal()
        XCTAssertTrue(eventually { replies.count(1) == 1 })
        XCTAssertEqual(replies.first(1)?["ok"] as? Bool, true)
        XCTAssertEqual(replies.first(1)?["name"] as? String, "Resume.pdf")
        XCTAssertEqual(replies.first(1)?["bytes"] as? Int, pdfBytes.count)
        XCTAssertEqual(onMain.most, 1, "deferred Preview open completed on replyQueue (.main)")
    }

    func testFailedPreviewLaunchReturnsIOOnceOnMainAndNeverDoubleCompletes() throws {
        let store = BankStore(directory: try tempDir(self))
        let key = DispatchSpecificKey<Bool>()
        let main = DispatchQueue(label: "test.safari.main.fail")
        main.setSpecific(key: key, value: true)
        let onMain = Overlap()

        let l = NativeLanes(
            replyQueue: main,
            openResume: { _, done in
                DispatchQueue.global().async {
                    // Simulate a failed launch followed by a stray duplicate callback.
                    done(false)
                    done(true)
                }
            },
            prepare: { request in
                NativeProtocol.prepare(request, store: store, source: .safari, canOpenResume: true)
            }
        )

        let replies = Replies()
        let job = "https://boards.greenhouse.io/acme/jobs/2"
        let pdf = Data("%PDF-1.4\n%%EOF\n".utf8)
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        _ = try letters.put(key: job, name: "Cover.pdf", pdf: pdf, body: "Body text.")
        l.submit(["op": "resumePut", "key": job, "name": "Resume.pdf", "pdf": pdf.base64EncodedString()]) { replies.add(0, $0) }

        for (id, req) in [
            (1, ["op": "resumeOpen", "key": job] as [String: Any]),
            (2, ["op": "resumeOpenData", "name": "Built.pdf", "pdf": pdf.base64EncodedString()]),
            (3, ["op": "coverOpen", "key": job]),
        ] {
            l.submit(req) { r in
                if DispatchQueue.getSpecific(key: key) == true { onMain.enter() }
                replies.add(id, r)
            }
        }

        XCTAssertTrue(eventually { replies.count(1) == 1 && replies.count(2) == 1 && replies.count(3) == 1 })
        Thread.sleep(forTimeInterval: 0.1)
        for id in 1...3 {
            XCTAssertEqual(replies.count(id), 1, "request \(id) must complete exactly once")
            XCTAssertEqual(replies.first(id)?["code"] as? String, "io", "request \(id): \(String(describing: replies.first(id)))")
            XCTAssertFalse((replies.first(id)?["error"] as? String ?? "").isEmpty)
        }
        XCTAssertEqual(onMain.most, 3, "every failed async open completed on replyQueue (.main)")
    }

    // MARK: async telemetry lane

    func testTelemetryLaneRunsAsynchronouslyAndNeverBlocksStore() throws {
        let store = BankStore(directory: try tempDir(self))
        let gate = DispatchSemaphore(value: 0)
        let entered = DispatchSemaphore(value: 0)
        let key = DispatchSpecificKey<Bool>()
        let main = DispatchQueue(label: "test.telemetry.reply")
        main.setSpecific(key: key, value: true)
        let onMain = Overlap()

        let l = NativeLanes(replyQueue: main) { request in
            if let op = (request as? [String: Any])?["op"] as? String, op == "fillReport" || op == "log" {
                entered.signal()
                _ = gate.wait(timeout: .now() + 5)
            }
            return NativeProtocol.handle(request, store: store, source: .safari)
        }

        let replies = Replies()
        let logReq = try wire(["op": "log", "entry": ["event": "fill", "host": "jobs.example"]])
        let fillReportReq = try wire([
            "op": "fillReport",
            "report": [
                "v": 1, "trigger": "fill", "exit": "done", "portal": "other",
                "scan": ["fields": 1, "capped": false, "nodesCapped": false, "unread": 0] as [String: Any],
                "filled": 1, "rowsDropped": 0, "rows": [] as [Any],
            ] as [String: Any],
            "meta": ["host": "jobs.example", "topHost": "jobs.example", "version": "1.0.0", "build": "", "dropped": 0] as [String: Any],
        ])

        // Submit telemetry ops, wait until the first is actively running on .telemetry, then verify .store answers inline.
        l.submit(logReq) { r in
            if DispatchQueue.getSpecific(key: key) == true { onMain.enter() }
            replies.add(0, r)
        }
        l.submit(fillReportReq) { r in
            if DispatchQueue.getSpecific(key: key) == true { onMain.enter() }
            replies.add(1, r)
        }
        XCTAssertEqual(entered.wait(timeout: .now() + 5), .success)
        XCTAssertEqual(replies.count(0), 0, "telemetry op runs asynchronously on its own lane")

        l.submit(["op": "get"]) { replies.add(2, $0) }
        l.submit(try wire(["op": "put", "baseRev": 0, "bank": bankJSON([answerJSON("aa")])])) { replies.add(3, $0) }
        l.submit(["op": "ping"]) { replies.add(4, $0) }

        XCTAssertEqual(replies.count(2), 1, "get is answered inline while .telemetry is blocked")
        XCTAssertEqual(replies.first(2)?["rev"] as? Int, 0)
        XCTAssertEqual(replies.count(3), 1, "put is answered inline while .telemetry is blocked")
        XCTAssertEqual(replies.first(3)?["rev"] as? Int, 1)
        XCTAssertEqual(replies.first(4)?["ok"] as? Bool, true)
        XCTAssertEqual(replies.count(0), 0)
        XCTAssertEqual(replies.count(1), 0)

        gate.signal()
        gate.signal()
        XCTAssertTrue(eventually { replies.count(0) == 1 && replies.count(1) == 1 })
        XCTAssertEqual(replies.first(0)?["ok"] as? Bool, true)
        XCTAssertEqual(replies.first(1)?["ok"] as? Bool, true)
        XCTAssertEqual(onMain.most, 2, "telemetry replies are delivered on replyQueue")
    }
}
