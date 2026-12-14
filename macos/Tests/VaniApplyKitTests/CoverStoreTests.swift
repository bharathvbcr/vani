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

    func testDeleteCatalogAndSharedBlobCleanup() throws {
        let store = BankStore(directory: try tempDir(self))
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        let e1 = try letters.put(key: job, name: "Cover_Letter.pdf", pdf: pdf(), body: "Shared cover letter body.")
        let e2 = try letters.put(key: other, name: "Cover_Letter.pdf", pdf: pdf(), body: "Shared cover letter body.")
        XCTAssertEqual(e1.file, e2.file)
        XCTAssertEqual(e1.textFile, e2.textFile)

        let listed = try letters.catalog()
        XCTAssertEqual(listed.count, 2)
        XCTAssertEqual(Set(listed.map(\.key)), Set([job, other]))

        // Deleting one key keeps blobs still referenced by the other key.
        let del1 = NativeProtocol.handle(["op": "coverDelete", "key": job], store: store, source: .chrome)
        XCTAssertEqual(del1["ok"] as? Bool, true)
        XCTAssertEqual(del1["removed"] as? Bool, true)
        XCTAssertNil(try letters.info(key: job))
        XCTAssertNotNil(try letters.get(key: other))
        XCTAssertTrue(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(e1.file).path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(e1.textFile).path))

        // Deleting an absent key returns removed: false and does not log.
        let delMissing = NativeProtocol.handle(["op": "coverDelete", "key": job], store: store, source: .chrome)
        XCTAssertEqual(delMissing["ok"] as? Bool, true)
        XCTAssertEqual(delMissing["removed"] as? Bool, false)

        // Deleting the last referencing key removes unreferenced blobs.
        let del2 = NativeProtocol.handle(["op": "coverDelete", "key": other], store: store, source: .safari)
        XCTAssertEqual(del2["ok"] as? Bool, true)
        XCTAssertEqual(del2["removed"] as? Bool, true)
        XCTAssertTrue(try letters.catalog().isEmpty)
        XCTAssertFalse(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(e1.file).path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(e1.textFile).path))

        // Activity log records removed counts without leaking filename or body text.
        let log = try store.recentActivity(limit: 20)
        XCTAssertEqual(log.filter { $0.event == .cover && $0.counts?["removed"] == 1 }.count, 2)
        let logged = String(decoding: try JSONEncoder().encode(log), as: UTF8.self)
        XCTAssertFalse(logged.contains("Shared cover letter"))
        XCTAssertFalse(logged.contains("Cover_Letter"))
    }

    func testEvictsOldestPickedAtEntryAtCapacityAndCleansUnreferencedBlobs() throws {
        let letters = CoverStore(directory: try tempDir(self))
        let oldestKey = "https://boards.greenhouse.io/acme/jobs/oldest"
        let oldestPDF = Data("%PDF-1.4\noldest-unique-pdf\n".utf8)
        let oldestEntry = try letters.put(key: oldestKey, name: "Cover_Letter.pdf", pdf: oldestPDF, body: "Oldest unique cover letter.")

        // Backdate the oldest entry's pickedAt in index.json so it is strictly oldest regardless of clock resolution.
        let indexURL = letters.directory.appendingPathComponent("index.json")
        var raw = try String(contentsOf: indexURL, encoding: .utf8)
        raw = raw.replacingOccurrences(of: oldestEntry.pickedAt, with: "2020-01-01T00:00:00Z")
        try Data(raw.utf8).write(to: indexURL)

        // Fill up to maxEntries (199 more distinct keys).
        for i in 1..<CoverStore.maxEntries {
            _ = try letters.put(key: "https://boards.greenhouse.io/acme/jobs/\(i)", name: "Cover_Letter.pdf", pdf: pdf(), body: "Letter \(i)")
        }
        XCTAssertEqual(try letters.catalog().count, CoverStore.maxEntries)
        XCTAssertNotNil(try letters.info(key: oldestKey))

        // Inserting the 201st job evicts the oldest entry and removes its unreferenced blobs.
        let newestKey = "https://boards.greenhouse.io/acme/jobs/newest"
        _ = try letters.put(key: newestKey, name: "Cover_Letter.pdf", pdf: pdf(), body: "Newest letter")

        XCTAssertEqual(try letters.catalog().count, CoverStore.maxEntries)
        XCTAssertNil(try letters.info(key: oldestKey))
        XCTAssertNotNil(try letters.info(key: newestKey))
        XCTAssertFalse(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(oldestEntry.file).path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(oldestEntry.textFile).path))
    }
}
