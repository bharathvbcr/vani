import Foundation
import XCTest
@testable import VaniApplyKit

/// The opener closure is `@Sendable`. A class box is how the test keeps the URL it was handed.
private final class URLLog: @unchecked Sendable {
    var urls: [URL] = []
}

/// The per-job resume ops: resumePut binds a PDF to a job page, resumeGet hands it back
/// to the tab being filled, resumeDelete unbinds it. A generated PDF with a neutral name
/// stands in for a real resume: no personal data in any test.
final class ResumeStoreTests: XCTestCase {
    let job = "https://boards.greenhouse.io/acme/jobs/123"
    let other = "https://jobs.lever.co/acme/abc-def"

    func pdf(_ size: Int = 2048, fill: UInt8 = 0x41) -> Data {
        var d = Data("%PDF-1.4\n".utf8)
        d.append(Data(repeating: fill, count: max(0, size - d.count)))
        return d
    }

    func call(_ req: [String: Any], _ store: BankStore) throws -> [String: Any] {
        let data = try JSONSerialization.data(withJSONObject: req)
        let reply = NativeProtocol.handle(try JSONSerialization.jsonObject(with: data), store: store, source: .chrome)
        return try JSONSerialization.jsonObject(with: JSONSerialization.data(withJSONObject: reply)) as! [String: Any]
    }

    func put(_ key: String, _ bytes: Data, name: String = "Resume_Test.pdf", _ store: BankStore) throws -> [String: Any] {
        try call(["op": "resumePut", "key": key, "name": name, "pdf": bytes.base64EncodedString()], store)
    }

    func testPutThenGetReturnsTheSameBytes() throws {
        let store = BankStore(directory: try tempDir(self))
        let bytes = pdf()
        let r = try put(job, bytes, store)
        XCTAssertEqual(r["ok"] as? Bool, true, "\(r)")
        XCTAssertEqual(r["bytes"] as? Int, bytes.count)

        let got = try call(["op": "resumeGet", "key": job], store)
        XCTAssertEqual(got["found"] as? Bool, true)
        XCTAssertEqual(got["name"] as? String, "Resume_Test.pdf")
        XCTAssertEqual(got["bytes"] as? Int, bytes.count)
        XCTAssertEqual(Data(base64Encoded: got["pdf"] as? String ?? ""), bytes)
        XCTAssertNotNil(got["pickedAt"] as? String)

        // The info op is what the popup shows: everything but the bytes.
        let info = try call(["op": "resumeInfo", "key": job], store)
        XCTAssertEqual(info["found"] as? Bool, true)
        XCTAssertEqual(info["name"] as? String, "Resume_Test.pdf")
        XCTAssertNil(info["pdf"])

        // Another job has nothing bound: no fallback to the one above.
        XCTAssertEqual(try call(["op": "resumeGet", "key": other], store)["found"] as? Bool, false)
        XCTAssertEqual(try call(["op": "resumeInfo", "key": other], store)["found"] as? Bool, false)
    }

    func testTheFileIsACopyInTheStoreNotAReferenceToTheOriginal() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        _ = try put(job, pdf(), store)
        let files = try FileManager.default.contentsOfDirectory(atPath: dir.appendingPathComponent("resumes").path)
        XCTAssertEqual(files.filter { $0.hasSuffix(".pdf") }.count, 1, "\(files)")
        XCTAssertTrue(files.contains("index.json"))
        // The stored name is not the file name on disk (the name is the owner's; the path is a hash).
        XCTAssertFalse(files.contains("Resume_Test.pdf"))
    }

    func testRebindingReplacesAndSharedBytesAreKeptUntilUnused() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        let a = pdf(fill: 0x41), b = pdf(fill: 0x42)
        _ = try put(job, a, store)
        _ = try put(other, a, store)
        _ = try put(job, b, name: "Resume_Other.pdf", store)
        XCTAssertEqual(Data(base64Encoded: try call(["op": "resumeGet", "key": job], store)["pdf"] as? String ?? ""), b)
        XCTAssertEqual(Data(base64Encoded: try call(["op": "resumeGet", "key": other], store)["pdf"] as? String ?? ""), a)

        XCTAssertEqual(try call(["op": "resumeDelete", "key": other], store)["ok"] as? Bool, true)
        XCTAssertEqual(try call(["op": "resumeGet", "key": other], store)["found"] as? Bool, false)
        let pdfs = try FileManager.default.contentsOfDirectory(atPath: dir.appendingPathComponent("resumes").path).filter { $0.hasSuffix(".pdf") }
        XCTAssertEqual(pdfs.count, 1, "the unused copy is removed: \(pdfs)")

        // Deleting what is not bound is not an error.
        XCTAssertEqual(try call(["op": "resumeDelete", "key": other], store)["ok"] as? Bool, true)
    }

    func testRefusalsStoreNothing() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        let good = pdf().base64EncodedString()
        let cases: [[String: Any]] = [
            ["op": "resumePut", "name": "a.pdf", "pdf": good],
            ["op": "resumePut", "key": "not a url", "name": "a.pdf", "pdf": good],
            ["op": "resumePut", "key": "file:///etc/passwd", "name": "a.pdf", "pdf": good],
            ["op": "resumePut", "key": job, "pdf": good],
            ["op": "resumePut", "key": job, "name": "a.docx", "pdf": good],
            ["op": "resumePut", "key": job, "name": "../a.pdf", "pdf": good],
            ["op": "resumePut", "key": job, "name": "a\n.pdf", "pdf": good],
            ["op": "resumePut", "key": job, "name": String(repeating: "x", count: 300) + ".pdf", "pdf": good],
            ["op": "resumePut", "key": job, "name": "a.pdf"],
            ["op": "resumePut", "key": job, "name": "a.pdf", "pdf": "%%% not base64"],
            ["op": "resumePut", "key": job, "name": "a.pdf", "pdf": Data("<html>".utf8).base64EncodedString()],
            ["op": "resumePut", "key": job, "name": "a.pdf", "pdf": ""],
            ["op": "resumePut", "key": job, "name": "a.pdf", "pdf": pdf(ResumeStore.maxBytes + 1).base64EncodedString()],
            ["op": "resumeGet"],
            ["op": "resumeGet", "key": 7],
            ["op": "resumeDelete", "key": "javascript:alert(1)"],
        ]
        for req in cases {
            let r = try call(req, store)
            XCTAssertNotNil(r["error"] as? String, "\(req["op"]!) \(req["key"] ?? "-") should be refused, got \(r)")
            XCTAssertNotNil(r["code"] as? String, "every refusal is coded: \(r)")
        }
        let tooBig = try call(["op": "resumePut", "key": job, "name": "a.pdf", "pdf": pdf(ResumeStore.maxBytes + 1).base64EncodedString()], store)
        XCTAssertEqual(tooBig["code"] as? String, "too_large")
        XCTAssertEqual(try call(["op": "resumeGet", "key": job], store)["found"] as? Bool, false)
        let resumes = dir.appendingPathComponent("resumes")
        let left = (try? FileManager.default.contentsOfDirectory(atPath: resumes.path)) ?? []
        XCTAssertTrue(left.allSatisfy { !$0.hasSuffix(".pdf") }, "nothing stored: \(left)")
    }

    func testAMissingOrTamperedFileIsReportedNeverSentAsIs() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        _ = try put(job, pdf(), store)
        let resumes = dir.appendingPathComponent("resumes")
        let file = try XCTUnwrap(try FileManager.default.contentsOfDirectory(atPath: resumes.path).first { $0.hasSuffix(".pdf") })

        // Replaced by something that is not a PDF.
        try Data("<html>".utf8).write(to: resumes.appendingPathComponent(file))
        let bad = try call(["op": "resumeGet", "key": job], store)
        XCTAssertEqual(bad["code"] as? String, "unreadable", "\(bad)")
        XCTAssertNil(bad["pdf"])

        // Grown past the cap behind the app's back.
        try pdf(ResumeStore.maxBytes + 10).write(to: resumes.appendingPathComponent(file))
        XCTAssertEqual(try call(["op": "resumeGet", "key": job], store)["code"] as? String, "too_large")

        // Deleted.
        try FileManager.default.removeItem(at: resumes.appendingPathComponent(file))
        let gone = try call(["op": "resumeGet", "key": job], store)
        XCTAssertEqual(gone["code"] as? String, "missing", "\(gone)")
        XCTAssertNotNil(gone["error"] as? String)
    }

    func testACorruptIndexIsReportedAndLeftInPlace() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        let resumes = dir.appendingPathComponent("resumes")
        try FileManager.default.createDirectory(at: resumes, withIntermediateDirectories: true)
        try Data("{not json".utf8).write(to: resumes.appendingPathComponent("index.json"))
        let r = try call(["op": "resumeGet", "key": job], store)
        XCTAssertEqual(r["code"] as? String, "unreadable", "\(r)")
        XCTAssertNotNil(try put(job, pdf(), store)["error"], "a write over a corrupt index would drop every binding")
        XCTAssertEqual(try Data(contentsOf: resumes.appendingPathComponent("index.json")), Data("{not json".utf8))
    }

    func testTheLargestResumeStillFitsInOneChromeReply() throws {
        let store = BankStore(directory: try tempDir(self))
        _ = try put(job, pdf(ResumeStore.maxBytes), store)
        let reply = NativeProtocol.handle(["op": "resumeGet", "key": job], store: store, source: .chrome)
        let framed = NativeMessaging.encodeReply(reply)
        XCTAssertLessThanOrEqual(framed.count - 4, NativeMessaging.maxReplyBytes)
        let decoded = try JSONSerialization.jsonObject(with: framed.dropFirst(4)) as? [String: Any]
        XCTAssertEqual(decoded?["found"] as? Bool, true, "the reply was not replaced by the too-large error")
    }

    func testTheBindingCountIsBounded() throws {
        let store = BankStore(directory: try tempDir(self))
        let bytes = pdf()
        for i in 0..<ResumeStore.maxEntries {
            XCTAssertEqual(try put("https://boards.greenhouse.io/acme/jobs/\(i)", bytes, store)["ok"] as? Bool, true)
        }
        let over = try put("https://boards.greenhouse.io/acme/jobs/over", bytes, store)
        XCTAssertEqual(over["code"] as? String, "full", "\(over)")
        // Rebinding a job already in the index is still allowed when full.
        XCTAssertEqual(try put("https://boards.greenhouse.io/acme/jobs/0", pdf(fill: 0x43), store)["ok"] as? Bool, true)
    }

    func testTheLogGetsAnEventAndACountNeverTheNameOrTheJob() throws {
        let store = BankStore(directory: try tempDir(self))
        _ = try put(job, pdf(), name: "Resume_Neutral_Name.pdf", store)
        _ = try call(["op": "resumeGet", "key": job], store)
        _ = try call(["op": "resumeDelete", "key": job], store)
        let entries = try store.recentActivity()
        XCTAssertEqual(entries.filter { $0.event == .resume }.count, 2, "put and delete are logged; a read is not")
        let raw = try String(contentsOf: store.directory.appendingPathComponent("activity.jsonl"), encoding: .utf8)
        XCTAssertFalse(raw.contains("Neutral"))
        XCTAssertFalse(raw.contains("greenhouse"))
    }

    func testResumeOpenWritesAPreviewCopyAndDoesNotLogOrReturnThePDF() throws {
        let store = BankStore(directory: try tempDir(self))
        let bytes = pdf()
        _ = try put(job, bytes, name: "Resume_Neutral_Name.pdf", store)
        let before = try store.recentActivity().count
        let opened = URLLog()
        let reply = NativeProtocol.handle(["op": "resumeOpen", "key": job], store: store, source: .chrome, openResume: { url in
            opened.urls.append(url)
            return true
        })
        XCTAssertEqual(reply["ok"] as? Bool, true, "\(reply)")
        XCTAssertNil(reply["pdf"])
        XCTAssertEqual(reply["name"] as? String, "Resume_Neutral_Name.pdf")
        XCTAssertEqual(reply["bytes"] as? Int, bytes.count)
        XCTAssertEqual(opened.urls.count, 1)
        XCTAssertEqual(try Data(contentsOf: opened.urls[0]), bytes)
        XCTAssertEqual(opened.urls[0].lastPathComponent, "Resume_Neutral_Name.pdf")
        XCTAssertFalse(opened.urls[0].path.contains(job))
        XCTAssertEqual(try store.recentActivity().count, before, "opening is not an activity-log event")
        let raw = try String(contentsOf: store.directory.appendingPathComponent("activity.jsonl"), encoding: .utf8)
        XCTAssertFalse(raw.contains("Neutral"))
        XCTAssertFalse(raw.contains("greenhouse"))
    }

    func testResumeOpenWithoutAnOpenerWritesNothing() throws {
        let store = BankStore(directory: try tempDir(self))
        _ = try put(job, pdf(), store)
        let reply = NativeProtocol.handle(["op": "resumeOpen", "key": job], store: store, source: .chrome)
        XCTAssertEqual(reply["code"] as? String, "unsupported", "\(reply)")
        XCTAssertNil(reply["pdf"])
        let missing = NativeProtocol.handle(["op": "resumeOpen", "key": other], store: store, source: .chrome, openResume: { _ in true })
        XCTAssertEqual(missing["found"] as? Bool, false)
        let refused = NativeProtocol.handle(["op": "resumeOpen", "key": job], store: store, source: .chrome, openResume: { _ in false })
        XCTAssertEqual(refused["code"] as? String, "io", "\(refused)")
        XCTAssertNil(refused["pdf"])
    }

    func testResumeOpenDataDoesNotStoreTheFile() throws {
        let store = BankStore(directory: try tempDir(self))
        let bytes = pdf()
        let opened = URLLog()
        let reply = NativeProtocol.handle(
            ["op": "resumeOpenData", "name": " Resume_Built.pdf ", "pdf": bytes.base64EncodedString()],
            store: store, source: .chrome, openResume: { opened.urls.append($0); return true })
        XCTAssertEqual(reply["ok"] as? Bool, true, "\(reply)")
        XCTAssertNil(reply["pdf"])
        XCTAssertEqual(reply["name"] as? String, "Resume_Built.pdf")
        XCTAssertEqual(opened.urls.count, 1)
        XCTAssertEqual(try Data(contentsOf: opened.urls[0]), bytes)
        XCTAssertEqual(try call(["op": "resumeInfo", "key": job], store)["found"] as? Bool, false, "a preview is not a saved resume")
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        XCTAssertEqual(try resumes.catalog(), [])

        opened.urls.removeAll()
        for bad in [
            ["op": "resumeOpenData", "name": "../a.pdf", "pdf": bytes.base64EncodedString()],
            ["op": "resumeOpenData", "name": "Resume_\u{202E}fdp.pdf", "pdf": bytes.base64EncodedString()],
            ["op": "resumeOpenData", "name": "a\u{200B}b.pdf", "pdf": bytes.base64EncodedString()],
            ["op": "resumeOpenData", "name": "a.docx", "pdf": bytes.base64EncodedString()],
            ["op": "resumeOpenData", "name": "a.pdf", "pdf": Data("<html>".utf8).base64EncodedString()],
            ["op": "resumeOpenData", "name": "a.pdf", "pdf": ""],
            ["op": "resumeOpenData", "name": "a.pdf"],
            ["op": "resumeOpenData", "pdf": bytes.base64EncodedString()],
        ] {
            let r = NativeProtocol.handle(bad, store: store, source: .chrome, openResume: { _ in true })
            XCTAssertEqual(r["code"] as? String, "bad_request", "\(bad) -> \(r)")
            XCTAssertNil(r["pdf"])
        }
        XCTAssertEqual(opened.urls.count, 0)
        let huge = NativeProtocol.handle(
            ["op": "resumeOpenData", "name": "a.pdf", "pdf": pdf(ResumeStore.maxBytes + 1).base64EncodedString()],
            store: store, source: .chrome, openResume: { _ in true })
        XCTAssertEqual(huge["code"] as? String, "too_large", "\(huge)")
        XCTAssertEqual(opened.urls.count, 0)
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .resume }.count, 0)
    }

    func testPreviewCopyRefusesAPathAndCapsTheCopies() throws {
        let bytes = pdf(fill: 0x42)
        XCTAssertNil(ResumeStore.checkedName("Resume_\u{202E}fdp.pdf"))
        XCTAssertNil(ResumeStore.checkedName("a\u{200B}b.pdf"))
        XCTAssertEqual(ResumeStore.checkedName("résumé.PDF"), "résumé.PDF")
        // A private root: the system temporary folder is shared with every other test process (and the app), so a
        // count of the copies in it raced with their writes under `swift test --parallel` (9 where the cap is 8).
        let temp = try tempDir(self)
        let url = try ResumeStore.previewCopy(name: "../Resume_Secret.pdf", data: bytes, in: temp)
        XCTAssertEqual(url.lastPathComponent, "Resume.pdf")
        let disguised = try ResumeStore.previewCopy(name: "Resume_\u{202E}fdp.pdf", data: bytes, in: temp)
        XCTAssertEqual(disguised.lastPathComponent, "Resume.pdf")
        XCTAssertFalse(url.pathComponents.contains(".."))
        XCTAssertEqual(url.deletingLastPathComponent().deletingLastPathComponent().lastPathComponent, ResumeStore.previewRootName)
        XCTAssertEqual(try Data(contentsOf: url), bytes)
        var last = url
        for _ in 0..<12 {
            last = try ResumeStore.previewCopy(name: "Resume_Acme.pdf", data: bytes, in: temp)
        }
        let root = last.deletingLastPathComponent().deletingLastPathComponent()
        let keys: Set<URLResourceKey> = [.isDirectoryKey]
        let kids = try FileManager.default.contentsOfDirectory(at: root, includingPropertiesForKeys: Array(keys), options: [.skipsHiddenFiles])
            .filter { (try? $0.resourceValues(forKeys: keys).isDirectory) == true }
        XCTAssertGreaterThan(kids.count, 0, "the directory listing has to see the copy that was just written")
        XCTAssertLessThanOrEqual(kids.count, ResumeStore.maxPreviewCopies)
        XCTAssertEqual(try Data(contentsOf: last), bytes)
        XCTAssertThrowsError(try ResumeStore.previewCopy(name: "a.pdf", data: Data("<html>".utf8)))
        XCTAssertThrowsError(try ResumeStore.previewCopy(name: "a.pdf", data: Data()))
    }

    func testCatalogAndMatch() throws {
        let store = BankStore(directory: try tempDir(self))
        let h = "https://utaustin.wd1.myworkdayjobs.com"
        let slug = "Forward-Deployed-Engineer_R_00049483"
        let canon = "\(h)/UTstaff/job/\(slug)"
        let apply = "\(h)/en-US/UTstaff/job/AUSTIN%2C-TX/\(slug)/apply/applyManually"
        _ = try put(canon, pdf(), name: "Resume_Acme.pdf", store)
        _ = try put(other, pdf(fill: 0x43), name: "Resume_Other.pdf", store)
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        let listed = try resumes.catalog()
        XCTAssertEqual(Set(listed.map(\.name)), ["Resume_Acme.pdf", "Resume_Other.pdf"])
        XCTAssertEqual(ResumeStore.match(urls: [apply], listed: listed)?.name, "Resume_Acme.pdf")
        XCTAssertEqual(ResumeStore.match(urls: ["javascript:alert(1)", other], listed: listed)?.name, "Resume_Other.pdf")
        XCTAssertNil(ResumeStore.match(urls: ["https://example.com/nope"], listed: listed))
        XCTAssertNil(ResumeStore.match(urls: [], listed: listed))
    }

    /// A resume saved before Workday ID segments were kept in the posting key is bound under main's shared
    /// title key (no ID segment); same-title requisitions must NOT auto-match it. Instead,
    /// `ambiguousLegacyMatches` surfaces it separately for opt-in reuse, and deleting a current binding
    /// leaves the shared legacy binding intact.
    func testMatchReadsThePostingKeyBeforeWorkdayIDSegments() throws {
        let store = BankStore(directory: try tempDir(self))
        let w = "https://acme.wd5.myworkdayjobs.com"
        let legacyKey = "\(w)/careers/job/Engineer"
        let req1URL = "\(w)/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply"
        let req2URL = "\(w)/en-US/careers/job/Seattle-WA/JR-2002/Engineer/apply"
        _ = try put(legacyKey, pdf(), name: "Resume_Old.pdf", store)
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        let listed = try resumes.catalog()

        // Neither same-title requisition auto-matches the ambiguous legacy key.
        XCTAssertNil(ResumeStore.match(urls: [req1URL], listed: listed))
        XCTAssertNil(ResumeStore.match(urls: [req2URL], listed: listed))
        XCTAssertNil(ResumeStore.match(urls: ["\(w)/careers/job/JR-2002/Designer"], listed: listed))

        // Both see it separately as an opt-in reuse candidate.
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: [req1URL], listed: listed).map(\.name), ["Resume_Old.pdf"])
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: [req2URL], listed: listed).map(\.name), ["Resume_Old.pdf"])
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: ["\(w)/careers/job/JR-2002/Designer"], listed: listed), [])

        // Explicit reuse onto JR-1001 binds the current key without touching the shared legacy entry.
        _ = try put("\(w)/careers/job/JR-1001/Engineer", pdf(fill: 0x43), name: "Resume_New.pdf", store)
        let both = try resumes.catalog()
        XCTAssertEqual(ResumeStore.match(urls: [req1URL], listed: both)?.name, "Resume_New.pdf")
        XCTAssertNil(ResumeStore.match(urls: [req2URL], listed: both))

        // Removing JR-1001's binding leaves the shared legacy binding intact for JR-2002.
        XCTAssertTrue(try resumes.delete(key: "\(w)/careers/job/JR-1001/Engineer"))
        let afterDelete = try resumes.catalog()
        XCTAssertNil(ResumeStore.match(urls: [req1URL], listed: afterDelete))
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: [req2URL], listed: afterDelete).map(\.name), ["Resume_Old.pdf"])
    }

    /// #621 kept LinkedIn's currentJobId in page keys. A resume bound before then on a search page sits under the
    /// bare search key, which every job on that page shared: it is never auto-matched, and is offered only as an
    /// explicit reuse candidate. A resume bound under a view page's slug URL is that page's own route key (match).
    func testLinkedInSearchKeyBeforeCurrentJobIdIsOfferedOnlyForReuse() throws {
        let store = BankStore(directory: try tempDir(self))
        let li = "https://www.linkedin.com/jobs"
        _ = try put("\(li)/search", pdf(), name: "Resume_Search.pdf", store)
        _ = try put("\(li)/view/staff-engineer-4489148114", pdf(fill: 0x42), name: "Resume_View.pdf", store)
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        let listed = try resumes.catalog()
        let search = "\(li)/search/?currentJobId=5550001111&keywords=engineer"

        XCTAssertEqual(ResumePageKey.legacyPostingKey(search), "\(li)/search")
        XCTAssertEqual(ResumePageKey.oldSwiftPostingKey(search), "\(li)/search")
        XCTAssertEqual(ResumePageKey.pageKey(search), "\(li)/search?currentJobId=5550001111")
        XCTAssertNil(ResumeStore.match(urls: [search], listed: listed))
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: [search], listed: listed).map(\.name), ["Resume_Search.pdf"])

        // The slug route's own key still matches, and is no shared candidate.
        let view = "\(li)/view/staff-engineer-4489148114/?refId=x"
        XCTAssertEqual(ResumeStore.match(urls: [view], listed: listed)?.name, "Resume_View.pdf")
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: [view], listed: listed), [])

        // PR #636 round 3: the same view page with ?currentJobId= naming its own posting still reads the slug key
        // automatically (it folds to this posting), and offers it as no shared candidate.
        let viewQuery = "\(li)/view/staff-engineer-4489148114/?currentJobId=4489148114"
        XCTAssertEqual(ResumeStore.match(urls: [viewQuery], listed: listed)?.name, "Resume_View.pdf")
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: [viewQuery], listed: listed), [])
    }

    /// PR #383 review: percent-escape-only differences (where no Workday requisition ID segment or query
    /// parameter was stripped) are unambiguous and continue to match automatically, whereas stripped-ID
    /// `oldSwiftPostingKey` bindings are ambiguous and surfaced only via `ambiguousLegacyMatches`.
    func testMatchReadsKeysTheOldSwiftNormalizerWrote() throws {
        let store = BankStore(directory: try tempDir(self))
        let w = "https://acme.wd5.myworkdayjobs.com"
        _ = try put("\(w)/careers/job/Engineer-II", pdf(), name: "Resume_Ambiguous.pdf", store)
        _ = try put("\(w)/careers/job/Engineer%2DII_JR1001", pdf(fill: 0x42), name: "Resume_EscapeOnly.pdf", store)
        _ = try put("https://jobs.example.com/a-b", pdf(fill: 0x43), name: "Resume_Board.pdf", store)
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        let listed = try resumes.catalog()

        // Stripped requisition ID (JR-1001) is ambiguous: never auto-matched, surfaced as opt-in candidate.
        XCTAssertNil(ResumeStore.match(urls: ["\(w)/careers/job/JR-1001/Engineer%2DII"], listed: listed))
        XCTAssertNil(ResumeStore.match(urls: ["\(w)/en-US/careers/job/Austin-TX/JR-1001/Engineer%2dII/apply"], listed: listed))
        XCTAssertEqual(ResumeStore.ambiguousLegacyMatches(urls: ["\(w)/careers/job/JR-1001/Engineer%2DII"], listed: listed).map(\.name), ["Resume_Ambiguous.pdf"])

        // Unambiguous percent-escape-only keys (ID in slug, or non-Workday board) still auto-match.
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/en-US/careers/job/Austin-TX/Engineer%2DII_JR1001/apply"], listed: listed)?.name, "Resume_EscapeOnly.pdf")
        XCTAssertEqual(ResumeStore.match(urls: ["https://jobs.example.com/a%2Db"], listed: listed)?.name, "Resume_Board.pdf")
        XCTAssertNil(ResumeStore.match(urls: ["\(w)/careers/job/JR-1001/Engineer%2DIII"], listed: listed))
        XCTAssertNil(ResumeStore.match(urls: ["https://jobs.example.com/a%2Dc"], listed: listed))

        // A binding under the current key still comes first.
        _ = try put("\(w)/careers/job/JR-1001/Engineer-II", pdf(fill: 0x44), name: "Resume_New.pdf", store)
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/careers/job/JR-1001/Engineer%2DII"], listed: try resumes.catalog())?.name, "Resume_New.pdf")
    }

    // MARK: - The most recent resume, offered for a job with none

    /// Bind `bytes` under `key` and make sure the next binding is strictly newer (pickedAt has millisecond resolution).
    func putThenWait(_ key: String, _ bytes: Data, name: String, _ store: BankStore) throws {
        XCTAssertEqual(try put(key, bytes, name: name, store)["ok"] as? Bool, true)
        Thread.sleep(forTimeInterval: 0.02)
    }

    func testResumeRecentOnAnEmptyStoreIsNotFoundAndUseRecentBindsNothing() throws {
        let store = BankStore(directory: try tempDir(self))
        XCTAssertEqual(try call(["op": "resumeRecent"], store) as NSDictionary, ["found": false])
        XCTAssertEqual(try call(["op": "resumeUseRecent", "key": job], store) as NSDictionary, ["found": false])
        XCTAssertEqual(try call(["op": "resumeGet", "key": job], store)["found"] as? Bool, false)
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .resume }.count, 0)
    }

    func testResumeRecentNamesTheNewestBindingAndNothingElse() throws {
        let store = BankStore(directory: try tempDir(self))
        try putThenWait(job, pdf(fill: 0x41), name: "Resume_Older.pdf", store)
        try putThenWait(other, pdf(fill: 0x42), name: "Resume_Newest.pdf", store)
        let r = try call(["op": "resumeRecent"], store)
        XCTAssertEqual(Set(r.keys), ["found", "name", "pickedAt"], "no key, no bytes, no hash: \(r.keys)")
        XCTAssertEqual(r["found"] as? Bool, true)
        XCTAssertEqual(r["name"] as? String, "Resume_Newest.pdf")
        XCTAssertNotNil(r["pickedAt"] as? String)
        let raw = String(describing: r)
        XCTAssertFalse(raw.contains("lever"), "another job's address is not in the reply")
        // A request that carries a key is not read by it: the answer is still the newest binding.
        XCTAssertEqual(try call(["op": "resumeRecent", "key": job], store)["name"] as? String, "Resume_Newest.pdf")
        // A read writes nothing to the log.
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .resume }.count, 2, "only the two puts")
    }

    func testResumeUseRecentBindsTheNewestPDFToThisJobAndAnswersLikeResumeGet() throws {
        let store = BankStore(directory: try tempDir(self))
        let a = pdf(fill: 0x41), b = pdf(fill: 0x42)
        try putThenWait(job, a, name: "Resume_Older.pdf", store)
        try putThenWait(other, b, name: "Resume_Newest.pdf", store)
        let third = "https://job-boards.greenhouse.io/acme/jobs/999"
        let r = try call(["op": "resumeUseRecent", "key": third], store)
        XCTAssertEqual(r["found"] as? Bool, true, "\(r)")
        XCTAssertEqual(r["name"] as? String, "Resume_Newest.pdf")
        XCTAssertEqual(r["bytes"] as? Int, b.count)
        XCTAssertEqual(Data(base64Encoded: r["pdf"] as? String ?? ""), b)
        XCTAssertNotNil(r["sha256"] as? String)
        XCTAssertNotNil(r["pickedAt"] as? String)
        // The binding was written: this job's own resumeGet now finds it, and the other jobs keep theirs.
        let got = try call(["op": "resumeGet", "key": third], store)
        XCTAssertEqual(Data(base64Encoded: got["pdf"] as? String ?? ""), b)
        XCTAssertEqual(Data(base64Encoded: try call(["op": "resumeGet", "key": job], store)["pdf"] as? String ?? ""), a)
        XCTAssertEqual(Data(base64Encoded: try call(["op": "resumeGet", "key": other], store)["pdf"] as? String ?? ""), b)
        // One .resume entry for the bind, with a count and never the name or the address.
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .resume }.count, 3)
        let log = try String(contentsOf: store.directory.appendingPathComponent("activity.jsonl"), encoding: .utf8)
        XCTAssertFalse(log.contains("Newest"))
        XCTAssertFalse(log.contains("999"))
        // The shared PDF is stored once.
        let pdfs = try FileManager.default.contentsOfDirectory(atPath: store.directory.appendingPathComponent("resumes").path).filter { $0.hasSuffix(".pdf") }
        XCTAssertEqual(pdfs.count, 2, "\(pdfs)")
    }

    func testResumeUseRecentOnTheJobThatAlreadyHoldsTheNewestRewritesNothing() throws {
        let store = BankStore(directory: try tempDir(self))
        try putThenWait(other, pdf(fill: 0x42), name: "Resume_Newest.pdf", store)
        let before = try Data(contentsOf: store.directory.appendingPathComponent("resumes/index.json"))
        let r = try call(["op": "resumeUseRecent", "key": other], store)
        XCTAssertEqual(r["found"] as? Bool, true)
        XCTAssertEqual(try Data(contentsOf: store.directory.appendingPathComponent("resumes/index.json")), before)
        XCTAssertEqual(try store.recentActivity().filter { $0.event == .resume }.count, 1)
    }

    func testResumeUseRecentRefusesAKeyThatIsNotAJobPageAndBindsNothing() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        try putThenWait(other, pdf(), name: "Resume_Newest.pdf", store)
        let long = "https://boards.greenhouse.io/acme/jobs/" + String(repeating: "9", count: 5000)
        let cases: [[String: Any]] = [
            ["op": "resumeUseRecent"],
            ["op": "resumeUseRecent", "key": 7],
            ["op": "resumeUseRecent", "key": ""],
            ["op": "resumeUseRecent", "key": "not a url"],
            ["op": "resumeUseRecent", "key": "file:///etc/passwd"],
            ["op": "resumeUseRecent", "key": "javascript:alert(1)"],
            ["op": "resumeUseRecent", "key": long],
            ["op": "resumeUseRecent", "key": "https://boards.greenhouse.io/acme/jobs/1\n2"],
        ]
        for c in cases {
            let r = try call(c, store)
            XCTAssertEqual(r["code"] as? String, "bad_request", "\(c.keys) \(r)")
            XCTAssertNotNil(r["error"] as? String)
        }
        let index = try JSONSerialization.jsonObject(with: Data(contentsOf: dir.appendingPathComponent("resumes/index.json"))) as? [String: Any]
        XCTAssertEqual((index?["entries"] as? [String: Any])?.count, 1, "nothing was bound by a refused request")
    }

    func testResumeUseRecentWithADamagedOrMissingNewestFileIsAnErrorNeverAWrongFile() throws {
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        try putThenWait(job, pdf(fill: 0x41), name: "Resume_Older.pdf", store)
        try putThenWait(other, pdf(fill: 0x42), name: "Resume_Newest.pdf", store)
        let resumes = dir.appendingPathComponent("resumes")
        let newest = try FileManager.default.contentsOfDirectory(atPath: resumes.path).filter { $0.hasSuffix(".pdf") }
        let hash = ResumeStore.hex(pdf(fill: 0x42))
        XCTAssertTrue(newest.contains("\(hash).pdf"))
        try Data("%PDF-1.4\ntampered".utf8).write(to: resumes.appendingPathComponent("\(hash).pdf"))
        let third = "https://job-boards.greenhouse.io/acme/jobs/999"
        let r = try call(["op": "resumeUseRecent", "key": third], store)
        XCTAssertNotNil(r["error"] as? String, "\(r)")
        XCTAssertNil(r["pdf"])
        XCTAssertEqual(try call(["op": "resumeGet", "key": third], store)["found"] as? Bool, false)
        try FileManager.default.removeItem(at: resumes.appendingPathComponent("\(hash).pdf"))
        XCTAssertNotNil(try call(["op": "resumeUseRecent", "key": third], store)["error"] as? String)
    }

    func testTheLargestResumeStillFitsInOneChromeReplyWhenUsedAsTheRecentOne() throws {
        let store = BankStore(directory: try tempDir(self))
        try putThenWait(other, pdf(ResumeStore.maxBytes), name: "Resume_Newest.pdf", store)
        let reply = NativeProtocol.handle(["op": "resumeUseRecent", "key": job], store: store, source: .chrome)
        let framed = NativeMessaging.encodeReply(reply, op: "resumeUseRecent")
        XCTAssertLessThanOrEqual(framed.count - 4, NativeMessaging.maxReplyBytes)
        let decoded = try JSONSerialization.jsonObject(with: framed.dropFirst(4)) as? [String: Any]
        XCTAssertEqual(decoded?["found"] as? Bool, true)
    }
}
