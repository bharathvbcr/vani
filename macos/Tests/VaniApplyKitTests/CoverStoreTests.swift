import Foundation
import XCTest
@testable import VaniApplyKit

private final class CoverURLLog: @unchecked Sendable {
    var urls: [URL] = []
}

final class CoverStoreTests: XCTestCase {
    let job = "https://boards.greenhouse.io/acme/jobs/1"
    let other = "https://jobs.lever.co/acme/other"

    func pdf() -> Data { Data("%PDF-1.4\ncover\n".utf8) }

    func mode(_ url: URL) throws -> Int {
        let attrs = try FileManager.default.attributesOfItem(atPath: url.path)
        return (attrs[.posixPermissions] as? NSNumber)?.intValue ?? -1
    }

    func testPutThenGetReturnsTheBodyAndNotTheOtherJob() throws {
        let store = BankStore(directory: try tempDir(self))
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        let entry = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: pdf(), body: "I want this role at Acme.")
        XCTAssertEqual(entry.bytes, pdf().count)
        XCTAssertEqual(try mode(letters.directory.appendingPathComponent(entry.textFile)), 0o600)
        XCTAssertEqual(try mode(letters.directory.appendingPathComponent(entry.file)), 0o600)
        let got = try letters.get(key: job)
        XCTAssertEqual(got?.body, "I want this role at Acme.")
        XCTAssertEqual(got?.pdf, pdf())
        XCTAssertNil(try letters.get(key: other))

        let info = NativeProtocol.handle(["op": "coverInfo", "key": job], store: store, source: .chrome)
        XCTAssertEqual(info["found"] as? Bool, true)
        XCTAssertNil(info["body"])
        XCTAssertNil(info["pdf"])

        let full = NativeProtocol.handle(["op": "coverGet", "key": job], store: store, source: .chrome)
        XCTAssertEqual(full["body"] as? String, "I want this role at Acme.")
        XCTAssertEqual(Data(base64Encoded: full["pdf"] as? String ?? ""), pdf())
        XCTAssertEqual(NativeProtocol.handle(["op": "coverGet", "key": other], store: store, source: .chrome)["found"] as? Bool, false)

        let log = try store.recentActivity(limit: 20)
        XCTAssertTrue(log.allSatisfy { entry in
            entry.event != .cover || (entry.counts?["chosen"] == 1 && entry.host == nil)
        })
        let logged = try JSONEncoder().encode(log)
        XCTAssertFalse(String(decoding: logged, as: UTF8.self).contains("I want this role"))
        XCTAssertFalse(String(decoding: logged, as: UTF8.self).contains("Cover_Letter"))
    }

    func testATextOnlyLetterHasNoPDFAndABadFileIsRefused() throws {
        let letters = CoverStore(directory: try tempDir(self))
        let entry = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: nil, body: "I want this role at Acme.")
        XCTAssertEqual(entry.bytes, 0)
        let got = try letters.get(key: job)
        XCTAssertNil(got?.pdf)
        XCTAssertEqual(got?.body, "I want this role at Acme.")
        XCTAssertThrowsError(try letters.put(key: job, name: "Cover_Letter.pdf", pdf: Data("nope".utf8), body: "text"))
        XCTAssertThrowsError(try letters.put(key: "", name: "Cover_Letter.pdf", pdf: nil, body: "text"))
        XCTAssertThrowsError(try letters.put(key: job, name: "Cover_Letter.pdf", pdf: nil, body: ""))
        XCTAssertThrowsError(try letters.put(key: job, name: "Cover_Letter.pdf", pdf: nil, body: String(repeating: "a", count: CoverStore.maxTextBytes + 1)))
        let again = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: nil, body: "I want this role at Acme.")
        XCTAssertEqual(again.textSHA256, entry.textSHA256)
        XCTAssertEqual(try letters.info(key: job)?.textFile, entry.textFile)
    }

    func testOpenDoesNotLogTheText() throws {
        let store = BankStore(directory: try tempDir(self))
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        _ = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: pdf(), body: "I want this role at Acme.")
        let box = CoverURLLog()
        let reply = NativeProtocol.handle(["op": "coverOpen", "key": job], store: store, source: .app, openResume: { url in
            box.urls.append(url)
            return true
        })
        XCTAssertEqual(reply["ok"] as? Bool, true)
        XCTAssertNil(reply["pdf"])
        XCTAssertNil(reply["body"])
        XCTAssertEqual(box.urls.count, 1)
        let logged = try store.recentActivity(limit: 20)
        XCTAssertFalse(logged.contains { $0.event == .cover })
        let text = String(decoding: try JSONEncoder().encode(logged), as: UTF8.self)
        XCTAssertFalse(text.contains("I want this role"))
        XCTAssertFalse(text.contains("Cover_Letter"))
    }

    func testCheckedNameRejectsUnsafeCharactersAndPutFallsBack() throws {
        XCTAssertEqual(CoverStore.checkedName("Cover_Letter.pdf"), "Cover_Letter.pdf")
        XCTAssertEqual(CoverStore.checkedName("  résumé_cover.PDF  "), "résumé_cover.PDF")

        let unsafe = [
            "../escape.pdf",
            "sub\\escape.pdf",
            "null\u{0000}byte.pdf",
            "ctrl\u{001F}.pdf",
            "del\u{007F}.pdf",
            "c1\u{0085}.pdf",
            "c1\u{009F}.pdf",
            "linesep\u{2028}.pdf",
            "parasep\u{2029}.pdf",
            "Cover_\u{202E}fdp.pdf",
            "zwsp\u{200B}.pdf",
            "a\u{FEFF}bom.pdf",
            ".pdf",
            "notes.txt",
            String(repeating: "a", count: 201) + ".pdf",
        ]
        for bad in unsafe {
            XCTAssertNil(CoverStore.checkedName(bad), "expected nil for \(bad.debugDescription)")
        }

        let letters = CoverStore(directory: try tempDir(self))
        let entry = try letters.put(key: job, name: "Cover_\u{202E}fdp.pdf", pdf: pdf(), body: "I want this role at Acme.")
        XCTAssertEqual(entry.name, "Cover_Letter.pdf")
    }

    func testPutRejectsNonURLKeysWithBadRequest() throws {
        let letters = CoverStore(directory: try tempDir(self))
        let invalid = [
            "gh:acme:1",
            "fx:alpha:1",
            "mailto:jobs@example.invalid",
            "javascript:alert(1)",
            "https://boards.greenhouse.io/acme/jobs/1 with space",
        ]
        for bad in invalid {
            XCTAssertThrowsError(try letters.put(key: bad, name: "Cover_Letter.pdf", pdf: nil, body: "I want this role at Acme."), "expected bad_request for \(bad)") { err in
                XCTAssertEqual((err as? CoverStore.Failure)?.code, "bad_request", "unexpected error for \(bad): \(err)")
            }
            XCTAssertNil(try letters.info(key: bad))
        }
    }

    func testLegacyNonURLEntriesInIndexDoNotBreakReadsOrNewWrites() throws {
        let store = BankStore(directory: try tempDir(self))
        let dir = store.directory.appendingPathComponent("letters", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let legacyJSON = """
        {"version":1,"entries":{"gh:acme:1":{"bytes":0,"file":"","name":"Cover_Letter.pdf","pickedAt":"2026-01-01T00:00:00Z","sha256":"","textBytes":5,"textFile":"0000000000000000000000000000000000000000000000000000000000000000.txt","textSHA256":"0000000000000000000000000000000000000000000000000000000000000000"}}}
        """
        try Data(legacyJSON.utf8).write(to: dir.appendingPathComponent("index.json"))

        let letters = CoverStore(directory: dir)
        XCTAssertNil(try letters.info(key: job))
        XCTAssertNil(try letters.get(key: job))

        let entry = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: pdf(), body: "I want this role at Acme.")
        XCTAssertEqual(entry.bytes, pdf().count)
        XCTAssertEqual(try letters.get(key: job)?.body, "I want this role at Acme.")

        let full = NativeProtocol.handle(["op": "coverGet", "key": job], store: store, source: .chrome)
        XCTAssertEqual(full["found"] as? Bool, true)
        XCTAssertEqual(full["body"] as? String, "I want this role at Acme.")
    }

    func testBindingTwoURLsSharesContentAddressedFiles() throws {
        let letters = CoverStore(directory: try tempDir(self))
        let e1 = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: pdf(), body: "Shared cover letter.")
        let e2 = try letters.put(key: other, name: "Cover_Letter.pdf", pdf: pdf(), body: "Shared cover letter.")
        XCTAssertEqual(e1.textFile, e2.textFile)
        XCTAssertEqual(e1.file, e2.file)
        XCTAssertEqual(e1.textSHA256, e2.textSHA256)
        XCTAssertEqual(e1.sha256, e2.sha256)

        let files = try FileManager.default.contentsOfDirectory(atPath: letters.directory.path)
        XCTAssertEqual(files.filter { $0.hasSuffix(".txt") }.count, 1)
        XCTAssertEqual(files.filter { $0.hasSuffix(".pdf") }.count, 1)
    }
}
