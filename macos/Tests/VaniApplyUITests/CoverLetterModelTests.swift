import Foundation
import XCTest
@testable import VaniApply
import VaniApplyKit

/// The cover letter flow in this process against a fake `vani jobs cover`. No real vani, no
/// Keychain, no owner state.
@MainActor
final class CoverLetterModelTests: XCTestCase {
    private struct Rig {
        let root: URL
        let bank: URL
        let state: URL
        let vani: URL
    }

    private final class OpenedURLs: @unchecked Sendable {
        private let lock = NSLock()
        private var urls: [URL] = []
        func append(_ url: URL) { lock.lock(); urls.append(url); lock.unlock() }
        var count: Int { lock.lock(); defer { lock.unlock() }; return urls.count }
    }

    private func rig(body: String = "Dear team, a short synthetic letter.", pdf: Data? = nil) throws -> Rig {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("vani-apply-cover-\(UUID().uuidString)")
        let bank = root.appendingPathComponent("bank"), state = root.appendingPathComponent("state")
        let letters = state.appendingPathComponent("letters")
        try FileManager.default.createDirectory(at: bank, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: letters, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: root) }
        let text = letters.appendingPathComponent("v1.txt")
        try Data(body.utf8).write(to: text)
        let useJSON: String
        if let pdf {
            let pdfURL = letters.appendingPathComponent("v1.pdf")
            try pdf.write(to: pdfURL)
            useJSON = "{\"version\":1,\"pdf\":true,\"text_path\":\"\(text.path)\",\"pdf_path\":\"\(pdfURL.path)\"}"
        } else {
            useJSON = "{\"version\":1,\"pdf\":false,\"text_path\":\"\(text.path)\"}"
        }
        let vani = root.appendingPathComponent("vani")
        let script = """
        #!/bin/sh
        case " $* " in
        *" build "*) echo '{"version":1,"pdf":false}' ;;
        *" use "*) echo '\(useJSON)' ;;
        esac
        """
        try Data(script.utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: vani.path)
        return Rig(root: root, bank: bank, state: state, vani: vani)
    }

    private func model(_ r: Rig, store: BankStore?) -> CoverLetterModel {
        let runner = DraftRunner(vaniBinary: r.vani, stateDir: r.state.path, key: { nil }, decisionKey: { nil })
        return CoverLetterModel(client: { CoverLetterClient(runner: runner) }, bankStore: { store })
    }

    private func eventually(_ what: String, _ done: () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(8)
        while !done() {
            if Date() > deadline { return XCTFail("timed out waiting for \(what)") }
            try await Task.sleep(nanoseconds: 10_000_000)
        }
    }

    private static let posting = "https://boards.greenhouse.io/acme/jobs/1"
    private static let apply = "https://jobs.lever.co/acme/role-1"

    private func makeJob(key: String = "fx:alpha:1", url: String? = CoverLetterModelTests.posting, applyURL: String? = nil) -> Job {
        var j = Job(key: key, company: "Acme", title: "Engineer")
        j.url = url
        j.applyURL = applyURL
        return j
    }

    private var job: Job { makeJob() }

    func testUseBindsTheLetterAndLogsIt() async throws {
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        let m = model(r, store: store)
        m.use(job)
        XCTAssertTrue(m.busy)
        XCTAssertEqual(m.status, "Using the letter…")
        try await eventually("use") { !m.busy }
        XCTAssertEqual(m.status, "v1 is the letter the browser may attach.")
        XCTAssertFalse(try store.recentActivity().isEmpty)
    }

    func testUseBindsPostingAndApplyURLsAndNativeProtocolServesAllCoverOps() async throws {
        let body = "Dear Acme team, I would love to build with you."
        let pdfData = Data("%PDF-1.4\ncover-letter\n".utf8)
        let r = try rig(body: body, pdf: pdfData)
        let store = BankStore(directory: r.bank, lockWait: 5)
        let m = model(r, store: store)

        let dual = makeJob(
            url: "https://job-boards.greenhouse.io/acme/jobs/42?utm_source=vani",
            applyURL: "https://jobs.lever.co/acme/role-42?ref=careers"
        )
        let expectedPosting = try XCTUnwrap(ResumePageKey.postingKey(try XCTUnwrap(dual.url)))
        let expectedApply = try XCTUnwrap(ResumePageKey.postingKey(try XCTUnwrap(dual.applyURL)))
        XCTAssertEqual(expectedPosting, "https://boards.greenhouse.io/acme/jobs/42")
        XCTAssertEqual(expectedApply, "https://jobs.lever.co/acme/role-42")

        m.use(dual)
        try await eventually("use") { !m.busy }
        XCTAssertEqual(m.status, "v1 is the letter the browser may attach.")

        let lettersDir = r.bank.appendingPathComponent("letters", isDirectory: true)
        let letters = CoverStore(directory: lettersDir)
        XCTAssertNil(try letters.info(key: dual.key), "internal job key must not be written")
        let postingEntry = try XCTUnwrap(try letters.info(key: expectedPosting))
        let applyEntry = try XCTUnwrap(try letters.info(key: expectedApply))
        XCTAssertEqual(postingEntry.textFile, applyEntry.textFile)
        XCTAssertEqual(postingEntry.file, applyEntry.file)

        let files = try FileManager.default.contentsOfDirectory(atPath: lettersDir.path)
        XCTAssertEqual(files.filter { $0.hasSuffix(".txt") }.count, 1)
        XCTAssertEqual(files.filter { $0.hasSuffix(".pdf") }.count, 1)

        let coverEvents = try store.recentActivity().filter { $0.event == .cover }
        XCTAssertEqual(coverEvents.count, 1, "binding two URLs must record one cover activity event")
        XCTAssertEqual(coverEvents.first?.counts, ["chosen": 1])

        for urlKey in [expectedPosting, expectedApply] {
            let info = NativeProtocol.handle(["op": "coverInfo", "key": urlKey], store: store, source: .chrome)
            XCTAssertEqual(info["found"] as? Bool, true, urlKey)
            XCTAssertEqual(info["name"] as? String, "Cover_Letter.pdf")
            XCTAssertEqual(info["bytes"] as? Int, pdfData.count)
            XCTAssertEqual(info["textBytes"] as? Int, body.utf8.count)
            XCTAssertNil(info["body"])
            XCTAssertNil(info["pdf"])

            let full = NativeProtocol.handle(["op": "coverGet", "key": urlKey], store: store, source: .chrome)
            XCTAssertEqual(full["found"] as? Bool, true, urlKey)
            XCTAssertEqual(full["body"] as? String, body)
            XCTAssertEqual(Data(base64Encoded: full["pdf"] as? String ?? ""), pdfData)

            let opened = OpenedURLs()
            let openReply = NativeProtocol.handle(["op": "coverOpen", "key": urlKey], store: store, source: .app, openResume: { url in
                opened.append(url)
                return true
            })
            XCTAssertEqual(openReply["ok"] as? Bool, true, urlKey)
            XCTAssertEqual(opened.count, 1)
        }
    }

    func testUseDeduplicatesIdenticalNormalizedURLs() async throws {
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        let m = model(r, store: store)
        let sameTarget = makeJob(
            url: "https://job-boards.greenhouse.io/acme/jobs/77?utm_source=a",
            applyURL: "https://boards.greenhouse.io/acme/jobs/77?utm_source=b"
        )
        m.use(sameTarget)
        try await eventually("use") { !m.busy }
        XCTAssertEqual(m.status, "v1 is the letter the browser may attach.")
        let full = NativeProtocol.handle(["op": "coverGet", "key": "https://boards.greenhouse.io/acme/jobs/77"], store: store, source: .chrome)
        XCTAssertEqual(full["found"] as? Bool, true)
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .cover }.count, 1)
    }

    /// A job with no http(s) address is refused before vani marks a version used: the browser could never
    /// fetch it, and nothing is written or logged.
    func testUseWithoutValidURLIsRefusedBeforeBinding() async throws {
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        let m = model(r, store: store)

        m.use(makeJob(url: nil, applyURL: nil))
        try await eventually("no url") { !m.busy }
        XCTAssertTrue(m.status.contains("no http(s) address a browser cover letter can be saved under"), m.status)
        XCTAssertTrue(m.statusIsWarning)

        m.use(makeJob(url: "mailto:jobs@example.invalid", applyURL: "not-a-url"))
        try await eventually("invalid urls") { !m.busy }
        XCTAssertTrue(m.status.contains("posting page has no address a browser cover letter can be saved under"), m.status)

        let letters = CoverStore(directory: r.bank.appendingPathComponent("letters", isDirectory: true))
        XCTAssertNil(try letters.info(key: "fx:alpha:1"))
        XCTAssertTrue(try store.recentActivity().isEmpty)
    }

    func testUseWithOneInvalidURLBindsValidOneAndReportsSkipped() async throws {
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        let m = model(r, store: store)
        m.use(makeJob(url: Self.posting, applyURL: "mailto:jobs@example.invalid"))
        try await eventually("partial skip") { !m.busy }
        XCTAssertTrue(m.status.contains("1 address"), m.status)
        XCTAssertTrue(m.status.contains("application page"), m.status)
        XCTAssertTrue(m.status.contains("browser cover letter"), m.status)
        let full = NativeProtocol.handle(["op": "coverGet", "key": Self.posting], store: store, source: .chrome)
        XCTAssertEqual(full["found"] as? Bool, true)
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .cover }.count, 1)
    }

    func testUseWhenStoreFillsAfterFirstURLReportsPartialFailureAndLogsOnce() async throws {
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        let letters = CoverStore(directory: r.bank.appendingPathComponent("letters", isDirectory: true))
        for i in 0..<(CoverStore.maxEntries - 1) {
            _ = try letters.put(key: "https://example.invalid/job/\(i)", name: "Cover_Letter.pdf", pdf: nil, body: "filler")
        }
        let m = model(r, store: store)
        m.use(makeJob(url: Self.posting, applyURL: Self.apply))
        try await eventually("partial fill") { !m.busy }
        XCTAssertTrue(m.status.contains("1 address"), m.status)
        XCTAssertTrue(m.status.contains("One address was not saved"), m.status)
        XCTAssertEqual(NativeProtocol.handle(["op": "coverGet", "key": Self.posting], store: store, source: .chrome)["found"] as? Bool, true)
        XCTAssertEqual(NativeProtocol.handle(["op": "coverGet", "key": Self.apply], store: store, source: .chrome)["found"] as? Bool, false)
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .cover }.count, 1)
    }

    func testBuildReportsTheSavedVersion() async throws {
        let r = try rig()
        let m = model(r, store: nil)
        m.build(job)
        XCTAssertTrue(m.busy)
        try await eventually("build") { !m.busy }
        XCTAssertEqual(m.status, "Saved the text of v1. The PDF could not be drawn.")
    }

    func testAnEmptyLetterAndNoStoreAreReportedNotBound() async throws {
        let empty = try rig(body: "")
        let m = model(empty, store: BankStore(directory: empty.bank))
        m.use(job)
        try await eventually("empty") { !m.busy }
        XCTAssertEqual(m.status, "The used letter could not be read.")

        let r = try rig()
        let n = model(r, store: nil)
        n.use(job)
        try await eventually("no store") { !n.busy }
        XCTAssertEqual(n.status, "The letter was marked used, but this app cannot hand it to the browser.")
    }

    func testASecondActionWhileBusyIsRefused() async throws {
        let r = try rig()
        let m = model(r, store: BankStore(directory: r.bank))
        m.use(job)
        m.build(job)
        XCTAssertEqual(m.status, "Using the letter…")
        try await eventually("use") { !m.busy }
    }

    /// Use logs to the bank, which takes its exclusive lock. Held by someone else, the wait is off
    /// the main actor: it keeps running, the model stays busy, and the use finishes on release.
    func testALockedBankDoesNotBlockTheMainActorDuringUse() async throws {
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        _ = try store.update { $0.settings.captureSelfId = true }
        let m = model(r, store: store)

        let fd = open(r.bank.appendingPathComponent("bank.lock").path, O_RDWR | O_CREAT, 0o600)
        XCTAssertGreaterThanOrEqual(fd, 0)
        XCTAssertEqual(flock(fd, LOCK_EX), 0)
        defer { flock(fd, LOCK_UN); close(fd) }

        m.use(job)
        var last = Date(), worst: TimeInterval = 0
        let until = Date().addingTimeInterval(0.8)
        while Date() < until {
            try await Task.sleep(nanoseconds: 10_000_000)
            worst = max(worst, Date().timeIntervalSince(last))
            last = Date()
        }
        XCTAssertTrue(m.busy, "the use finished while the bank lock was still held")
        XCTAssertEqual(m.status, "Using the letter…")
        XCTAssertLessThan(worst, 0.25, "the main actor stalled for \(worst) s while the log waited for the bank lock")
        flock(fd, LOCK_UN)
        try await eventually("use after release") { !m.busy }
        XCTAssertEqual(m.status, "v1 is the letter the browser may attach.")
        XCTAssertFalse(try store.recentActivity().isEmpty)
    }

    func testCoverLetterModelAnnouncesBuildUseAndDeleteThroughFeedbackCoordinator() async throws {
        var announcements: [String] = []
        let coordinator = FeedbackCoordinator(
            announcer: AccessibilityAnnouncer { message, _ in announcements.append(message) },
            isVoiceOverEnabled: { false },
            observesVoiceOverChanges: false
        )
        let r = try rig()
        let store = BankStore(directory: r.bank, lockWait: 5)
        let m = model(r, store: store)
        m.feedback = coordinator

        m.build(job)
        try await eventually("build") { !m.busy }
        XCTAssertEqual(announcements, [
            "Building the letter…",
            "Saved the text of v1. The PDF could not be drawn.",
        ])

        announcements.removeAll()
        m.use(job)
        try await eventually("use") { !m.busy }
        XCTAssertEqual(announcements, [
            "Using the letter…",
            "v1 is the letter the browser may attach.",
        ])

        announcements.removeAll()
        m.delete(job)
        try await eventually("delete") { !m.busy }
        XCTAssertEqual(announcements, [
            "Deleting the letter…",
            "No stored cover letter to delete for this job.",
        ])
    }
}
