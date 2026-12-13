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

    /// A resume saved before Workday ID segments were kept in the posting key is bound under main's key
    /// (no ID segment); the job's new URL still finds it, and a different title does not.
    func testMatchReadsThePostingKeyBeforeWorkdayIDSegments() throws {
        let store = BankStore(directory: try tempDir(self))
        let w = "https://acme.wd5.myworkdayjobs.com"
        _ = try put("\(w)/careers/job/Engineer", pdf(), name: "Resume_Old.pdf", store)
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        let listed = try resumes.catalog()
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply"], listed: listed)?.name, "Resume_Old.pdf")
        XCTAssertNil(ResumeStore.match(urls: ["\(w)/careers/job/JR-2002/Designer"], listed: listed))
        _ = try put("\(w)/careers/job/JR-1001/Engineer", pdf(fill: 0x43), name: "Resume_New.pdf", store)
        let both = try resumes.catalog()
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/careers/job/JR-1001/Engineer"], listed: both)?.name, "Resume_New.pdf")
    }

    /// PR #383 review: the Mac app before 44a2e9fb percent-decoded every path escape, so a resume it bound for
    /// .../JR-1001/Engineer%2DII sits under .../job/Engineer-II, which neither the current posting key nor main's
    /// extension key (it keeps %2D) reads. The old spelling is read as a fallback, so the job still finds it.
    func testMatchReadsKeysTheOldSwiftNormalizerWrote() throws {
        let store = BankStore(directory: try tempDir(self))
        let w = "https://acme.wd5.myworkdayjobs.com"
        _ = try put("\(w)/careers/job/Engineer-II", pdf(), name: "Resume_Workday.pdf", store)
        _ = try put("https://jobs.example.com/a-b", pdf(fill: 0x43), name: "Resume_Board.pdf", store)
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes"))
        let listed = try resumes.catalog()
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/careers/job/JR-1001/Engineer%2DII"], listed: listed)?.name, "Resume_Workday.pdf")
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/en-US/careers/job/Austin-TX/JR-1001/Engineer%2dII/apply"], listed: listed)?.name, "Resume_Workday.pdf")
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

    // MARK: - Workday key normalization and legacy route retirement

    /// Seed an index.json v1 entry under an arbitrary legacy key directly on disk (simulating an
    /// older app build before Workday routes folded to one canonical postingKey).
    private func seedLegacyEntry(key: String, name: String, data: Data, pickedAt: String = "2026-06-01T12:00:00Z", in store: BankStore) throws {
        let resumesDir = store.directory.appendingPathComponent("resumes", isDirectory: true)
        try FileManager.default.createDirectory(at: resumesDir, withIntermediateDirectories: true)
        let sha = ResumeStore.hex(data)
        let file = "\(sha).pdf"
        try data.write(to: resumesDir.appendingPathComponent(file), options: .atomic)
        let indexURL = resumesDir.appendingPathComponent("index.json")
        var entries: [String: [String: Any]] = [:]
        if let existing = try? Data(contentsOf: indexURL),
           let obj = try? JSONSerialization.jsonObject(with: existing) as? [String: Any],
           let prev = obj["entries"] as? [String: [String: Any]] {
            entries = prev
        }
        entries[key] = [
            "file": file,
            "name": name,
            "bytes": data.count,
            "sha256": sha,
            "pickedAt": pickedAt,
        ]
        let payload: [String: Any] = ["version": 1, "entries": entries]
        let encoded = try JSONSerialization.data(withJSONObject: payload, options: [.sortedKeys])
        try encoded.write(to: indexURL, options: .atomic)
    }

    private func rawIndexKeys(in store: BankStore) throws -> Set<String> {
        let indexURL = store.directory.appendingPathComponent("resumes/index.json")
        let data = try Data(contentsOf: indexURL)
        let obj = try JSONSerialization.jsonObject(with: data) as? [String: Any]
        let entries = obj?["entries"] as? [String: Any] ?? [:]
        return Set(entries.keys)
    }

    func testLegacyWorkdayRouteEntryResolvesAndRetiresWithFoldedOrRawKey() throws {
        let store = BankStore(directory: try tempDir(self))
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes", isDirectory: true))
        let w = "https://utaustin.wd1.myworkdayjobs.com"
        let legacyDirect = "\(w)/UTstaff/job/AUSTIN-TX/FDE_R_1"
        let rawApply = "\(w)/en-US/UTstaff/job/AUSTIN%2C-TX/FDE_R_1/apply/applyManually"
        let folded = "\(w)/UTstaff/job/FDE_R_1"
        let oldBytes = pdf(fill: 0x41)
        let newBytes = pdf(fill: 0x42)

        try seedLegacyEntry(key: legacyDirect, name: "Resume_Legacy.pdf", data: oldBytes, in: store)

        // Folded key and another raw Workday route both resolve via info, get, and resumeOpen (Chrome & Safari).
        XCTAssertEqual(try resumes.info(key: folded)?.name, "Resume_Legacy.pdf")
        XCTAssertEqual(try resumes.info(key: rawApply)?.name, "Resume_Legacy.pdf")
        XCTAssertEqual(try resumes.get(key: folded)?.data, oldBytes)
        XCTAssertEqual(try resumes.get(key: rawApply)?.data, oldBytes)

        for source: Source in [.chrome, .safari] {
            let opened = URLLog()
            let openReply = NativeProtocol.handle(["op": "resumeOpen", "key": folded], store: store, source: source, openResume: {
                opened.urls.append($0)
                return true
            })
            XCTAssertEqual(openReply["ok"] as? Bool, true, "\(source): \(openReply)")
            XCTAssertEqual(openReply["name"] as? String, "Resume_Legacy.pdf")
            XCTAssertEqual(opened.urls.count, 1)
        }

        // ResumeStore.match also recovers the legacy route entry from a folded key or different route.
        let listed = try resumes.catalog()
        XCTAssertEqual(ResumeStore.match(urls: [folded], listed: listed)?.name, "Resume_Legacy.pdf")
        XCTAssertEqual(ResumeStore.match(urls: [rawApply], listed: listed)?.name, "Resume_Legacy.pdf")

        // Replacing with a folded key stores under canonical key and retires the legacy route key + unused PDF.
        _ = try resumes.put(key: folded, name: "Resume_New.pdf", data: newBytes)
        XCTAssertEqual(try rawIndexKeys(in: store), [folded])
        XCTAssertEqual(try resumes.get(key: rawApply)?.data, newBytes)
        let pdfFilesAfterPut = try FileManager.default.contentsOfDirectory(atPath: resumes.directory.path).filter { $0.hasSuffix(".pdf") }
        XCTAssertEqual(pdfFilesAfterPut, ["\(ResumeStore.hex(newBytes)).pdf"])

        // Deleting a legacy route entry using a folded key removes it completely.
        let store2 = BankStore(directory: try tempDir(self))
        let resumes2 = ResumeStore(directory: store2.directory.appendingPathComponent("resumes", isDirectory: true))
        try seedLegacyEntry(key: legacyDirect, name: "Resume_Legacy.pdf", data: oldBytes, in: store2)
        XCTAssertEqual(try resumes2.delete(key: folded), true)
        XCTAssertEqual(try rawIndexKeys(in: store2), [])
        XCTAssertNil(try resumes2.info(key: folded))
        XCTAssertNil(try resumes2.info(key: legacyDirect))

        // Deleting a legacy route entry using a different raw Workday route also removes it completely.
        let store3 = BankStore(directory: try tempDir(self))
        let resumes3 = ResumeStore(directory: store3.directory.appendingPathComponent("resumes", isDirectory: true))
        try seedLegacyEntry(key: legacyDirect, name: "Resume_Legacy.pdf", data: oldBytes, in: store3)
        XCTAssertEqual(try resumes3.delete(key: rawApply), true)
        XCTAssertEqual(try rawIndexKeys(in: store3), [])
    }

    func testPutReplacingLegacyWorkdayEntryDoesNotConsumeExtraSlotAtMaxEntries() throws {
        let store = BankStore(directory: try tempDir(self))
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes", isDirectory: true))
        let w = "https://utaustin.wd1.myworkdayjobs.com"
        let legacyDirect = "\(w)/UTstaff/job/AUSTIN-TX/FDE_R_1"
        let folded = "\(w)/UTstaff/job/FDE_R_1"
        let filler = pdf(fill: 0x41)

        try seedLegacyEntry(key: legacyDirect, name: "Resume_Legacy.pdf", data: filler, in: store)
        for i in 0..<(ResumeStore.maxEntries - 1) {
            _ = try resumes.put(key: "https://boards.greenhouse.io/acme/jobs/\(i)", name: "Resume_\(i).pdf", data: filler)
        }
        XCTAssertEqual(try rawIndexKeys(in: store).count, ResumeStore.maxEntries)

        // Replacing the legacy Workday entry via its folded key succeeds at maxEntries without consuming an extra slot.
        let replacement = pdf(fill: 0x42)
        let entry = try resumes.put(key: folded, name: "Resume_Replaced.pdf", data: replacement)
        XCTAssertEqual(entry.name, "Resume_Replaced.pdf")
        let keys = try rawIndexKeys(in: store)
        XCTAssertEqual(keys.count, ResumeStore.maxEntries)
        XCTAssertTrue(keys.contains(folded))
        XCTAssertFalse(keys.contains(legacyDirect))
    }

    func testPutAndDeleteKeepSharedLegacyPostingKeySafeForOtherRequisitions() throws {
        let store = BankStore(directory: try tempDir(self))
        let resumes = ResumeStore(directory: store.directory.appendingPathComponent("resumes", isDirectory: true))
        let w = "https://acme.wd5.myworkdayjobs.com"
        let sharedLegacy = "\(w)/careers/job/Engineer"
        let req1Raw = "\(w)/en-US/careers/job/Austin-TX/JR-1001/Engineer/apply/applyManually"
        let req1Folded = "\(w)/careers/job/JR-1001/Engineer"
        let req2Folded = "\(w)/careers/job/JR-2002/Engineer"
        let sharedBytes = pdf(fill: 0x41)
        let req1Bytes = pdf(fill: 0x42)

        try seedLegacyEntry(key: sharedLegacy, name: "Resume_Shared.pdf", data: sharedBytes, in: store)

        // Both requisitions initially read the shared legacyPostingKey fallback.
        XCTAssertEqual(try resumes.info(key: req1Folded)?.name, "Resume_Shared.pdf")
        XCTAssertEqual(try resumes.get(key: req1Raw)?.data, sharedBytes)
        XCTAssertEqual(try resumes.info(key: req2Folded)?.name, "Resume_Shared.pdf")

        // Put for JR-1001 stores under JR-1001's canonical key and leaves the shared legacyPostingKey intact.
        _ = try resumes.put(key: req1Raw, name: "Resume_Req1.pdf", data: req1Bytes)
        XCTAssertEqual(try rawIndexKeys(in: store), [sharedLegacy, req1Folded])
        XCTAssertEqual(try resumes.get(key: req1Folded)?.data, req1Bytes)
        XCTAssertEqual(try resumes.get(key: req2Folded)?.data, sharedBytes)

        // Delete for JR-1001 removes JR-1001's binding while keeping the shared legacyPostingKey intact for JR-2002.
        XCTAssertEqual(try resumes.delete(key: req1Folded), true)
        XCTAssertEqual(try rawIndexKeys(in: store), [sharedLegacy])
        XCTAssertEqual(try resumes.get(key: req2Folded)?.data, sharedBytes)

        // Deleting the shared key directly removes it.
        XCTAssertEqual(try resumes.delete(key: sharedLegacy), true)
        XCTAssertEqual(try rawIndexKeys(in: store), [])
    }
}
