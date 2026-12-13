import Foundation
import XCTest
@testable import VaniApplyKit

private final class CoverURLLog: @unchecked Sendable {
    var urls: [URL] = []
}

private final class MockCoverJobsBackend: JobsBackend, @unchecked Sendable {
    private let lock = NSLock()
    private var calls: [String] = []
    private let handler: @Sendable (String) throws -> JobMatch

    init(_ handler: @escaping @Sendable (String) throws -> JobMatch) {
        self.handler = handler
    }

    var findCalls: [String] { lock.withLock { calls } }

    func find(url: String) throws -> JobMatch {
        lock.withLock { calls.append(url) }
        return try handler(url)
    }

    func markApplied(key: String) throws { throw BankError("unused") }
    func ingest(payload: Data) throws -> Data { throw BankError("unused") }
}

private func decodeJobMatch(_ json: String) throws -> JobMatch {
    try JSONDecoder().decode(JobMatch.self, from: Data(json.utf8))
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

    func testV1IndexMigratesToV2OnFirstReadWithoutDataLoss() throws {
        let dir = try tempDir(self)
        let letters = CoverStore(directory: dir)
        let body = "Legacy v1 cover letter."
        let pdfData = pdf()
        // Seed a valid v1 store by writing with put, then rewriting index.json in v1 schema (no aliases).
        let seeded = try letters.put(key: "gh:acme:1", name: "Cover_Letter.pdf", pdf: pdfData, body: body)
        let v1: [String: Any] = [
            "version": 1,
            "entries": [
                "gh:acme:1": [
                    "file": seeded.file,
                    "textFile": seeded.textFile,
                    "name": seeded.name,
                    "bytes": seeded.bytes,
                    "textBytes": seeded.textBytes,
                    "sha256": seeded.sha256,
                    "textSHA256": seeded.textSHA256,
                    "pickedAt": seeded.pickedAt,
                ],
            ],
        ]
        let indexURL = dir.appendingPathComponent("index.json")
        try JSONSerialization.data(withJSONObject: v1, options: [.sortedKeys]).write(to: indexURL)

        let info = try letters.info(key: "gh:acme:1")
        XCTAssertEqual(info, seeded)
        let got = try letters.get(key: "gh:acme:1")
        XCTAssertEqual(got?.body, body)
        XCTAssertEqual(got?.pdf, pdfData)

        let migratedObj = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(contentsOf: indexURL)) as? [String: Any])
        XCTAssertEqual(migratedObj["version"] as? Int, CoverStore.formatVersion)
        let migratedEntries = try XCTUnwrap(migratedObj["entries"] as? [String: Any])
        XCTAssertNotNil(migratedEntries["gh:acme:1"])
        let migratedAliases = try XCTUnwrap(migratedObj["aliases"] as? [String: String])
        XCTAssertEqual(migratedAliases, [:])

        // Unknown version and v2 missing aliases are rejected as unreadable.
        try Data(#"{"version":3,"entries":{},"aliases":{}}"#.utf8).write(to: indexURL)
        XCTAssertThrowsError(try letters.info(key: "gh:acme:1")) { err in
            XCTAssertEqual((err as? CoverStore.Failure)?.code, "unreadable")
        }
        try Data(#"{"version":2,"entries":{}}"#.utf8).write(to: indexURL)
        XCTAssertThrowsError(try letters.info(key: "gh:acme:1")) { err in
            XCTAssertEqual((err as? CoverStore.Failure)?.code, "unreadable")
        }
    }

    func testDualIndexResolvesAliasesAndCountsCanonicalEntriesOnly() throws {
        let dir = try tempDir(self)
        let letters = CoverStore(directory: dir)
        let posting = "https://job-boards.greenhouse.io/acme/jobs/1?utm_source=feed"
        let apply = "https://apply.acme.com/roles/1?ref=email"
        let entry = try letters.put(
            key: "gh:acme:1",
            name: "Cover_Letter.pdf",
            pdf: pdf(),
            body: "Dual-indexed letter.",
            urls: [posting, apply, "mailto:jobs@acme.com", ""]
        )

        XCTAssertEqual(try letters.info(key: "gh:acme:1"), entry)
        XCTAssertEqual(try letters.get(key: "https://boards.greenhouse.io/acme/jobs/1")?.body, "Dual-indexed letter.")
        XCTAssertEqual(try letters.get(key: "https://apply.acme.com/roles/1")?.body, "Dual-indexed letter.")
        XCTAssertNil(try letters.info(key: other))

        let raw = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(contentsOf: dir.appendingPathComponent("index.json"))) as? [String: Any])
        XCTAssertEqual(raw["version"] as? Int, CoverStore.formatVersion)
        XCTAssertEqual((raw["entries"] as? [String: Any])?.count, 1)
        XCTAssertEqual(raw["aliases"] as? [String: String], [
            "https://boards.greenhouse.io/acme/jobs/1": "gh:acme:1",
            "https://apply.acme.com/roles/1": "gh:acme:1",
        ])

        // Fill up to CoverStore.maxEntries with 2 URL aliases per job: each job consumes 1 entry.
        for i in 2...CoverStore.maxEntries {
            _ = try letters.put(
                key: "gh:acme:\(i)",
                name: "Cover_Letter.pdf",
                pdf: nil,
                body: "Letter \(i)",
                urls: ["https://boards.greenhouse.io/acme/jobs/\(i)", "https://apply.acme.com/roles/\(i)"]
            )
        }
        // Replacing an existing canonical entry is allowed at capacity.
        _ = try letters.put(key: "gh:acme:1", name: "Cover_Letter.pdf", pdf: nil, body: "Updated 1", urls: [posting])
        // Adding a 201st canonical job fails with "full".
        XCTAssertThrowsError(try letters.put(key: "gh:acme:201", name: "Cover_Letter.pdf", pdf: nil, body: "Too many")) { err in
            XCTAssertEqual((err as? CoverStore.Failure)?.code, "full")
        }
    }

    func testOverwritingCoverReplacesAliasesAndCleansOrphanFiles() throws {
        let dir = try tempDir(self)
        let letters = CoverStore(directory: dir)
        let pdf1 = Data("%PDF-1.4\nv1\n".utf8)
        let pdf2 = Data("%PDF-1.4\nv2\n".utf8)
        let oldApply = "https://old.apply.acme.com/1"
        let newApply = "https://new.apply.acme.com/1"

        let e1 = try letters.put(key: "gh:acme:1", name: "Cover_Letter.pdf", pdf: pdf1, body: "Shared text", urls: [job, oldApply])
        _ = try letters.put(key: "gh:other:2", name: "Cover_Letter.pdf", pdf: nil, body: "Shared text", urls: [other])

        let e2 = try letters.put(key: "gh:acme:1", name: "Cover_Letter.pdf", pdf: pdf2, body: "New text", urls: [job, newApply])
        XCTAssertNotEqual(e1.file, e2.file)
        XCTAssertNotEqual(e1.textFile, e2.textFile)

        // Stale alias removed, new alias resolves.
        XCTAssertNil(try letters.info(key: oldApply))
        XCTAssertEqual(try letters.get(key: newApply)?.body, "New text")
        XCTAssertEqual(try letters.get(key: newApply)?.pdf, pdf2)

        // Orphaned PDF was removed; text file still referenced by gh:other:2 was kept.
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent(e1.file).path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: dir.appendingPathComponent(e1.textFile).path))

        // Once gh:other:2 stops referencing the old text file, it is removed too.
        _ = try letters.put(key: "gh:other:2", name: "Cover_Letter.pdf", pdf: nil, body: "Different text", urls: [other])
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent(e1.textFile).path))
    }

    func testNativeProtocolResolvesLocalAliasWithoutCallingJobsBackend() throws {
        let store = BankStore(directory: try tempDir(self))
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        let apply = "https://apply.acme.com/roles/1"
        _ = try letters.put(
            key: "gh:acme:1",
            name: "Cover_Letter.pdf",
            pdf: pdf(),
            body: "Local alias hit.",
            urls: ["https://job-boards.greenhouse.io/acme/jobs/1?utm_source=x", apply]
        )

        let jobs = MockCoverJobsBackend { _ in throw BankError("should not be called") }
        let info = NativeProtocol.handle(["op": "coverInfo", "key": job], store: store, source: .chrome, jobs: jobs)
        XCTAssertEqual(info["found"] as? Bool, true)
        XCTAssertEqual(info["name"] as? String, "Cover_Letter.pdf")

        let got = NativeProtocol.handle(["op": "coverGet", "key": apply], store: store, source: .chrome, jobs: jobs)
        XCTAssertEqual(got["found"] as? Bool, true)
        XCTAssertEqual(got["body"] as? String, "Local alias hit.")
        XCTAssertEqual(Data(base64Encoded: got["pdf"] as? String ?? ""), pdf())

        let box = CoverURLLog()
        let opened = NativeProtocol.handle(["op": "coverOpen", "key": job], store: store, source: .chrome, jobs: jobs, openResume: { url in
            box.urls.append(url)
            return true
        })
        XCTAssertEqual(opened["ok"] as? Bool, true)
        XCTAssertEqual(box.urls.count, 1)
        XCTAssertTrue(jobs.findCalls.isEmpty, "local alias hits must never invoke JobsBackend")
    }

    func testNativeProtocolFallsBackToJobsBackendOnAliasMiss() throws {
        let store = BankStore(directory: try tempDir(self))
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        let redirected = "https://ats.redirect.example/apply/999"

        // Empty store skips JobsBackend completely.
        let emptyJobs = MockCoverJobsBackend { _ in throw BankError("should not be called when empty") }
        XCTAssertEqual(NativeProtocol.handle(["op": "coverGet", "key": redirected], store: store, source: .chrome, jobs: emptyJobs)["found"] as? Bool, false)
        XCTAssertTrue(emptyJobs.findCalls.isEmpty)

        // Store canonical entry under job.key without the redirected URL.
        _ = try letters.put(key: "gh:acme:1", name: "Cover_Letter.pdf", pdf: pdf(), body: "Fallback hit.", urls: [job])

        let jobs = MockCoverJobsBackend { url in
            try decodeJobMatch("""
            {"url":"\(url)","matches":1,"job":{"key":"gh:acme:1","company":"Acme","title":"Engineer","status":"digested","matched_on":"url"}}
            """)
        }

        let info = NativeProtocol.handle(["op": "coverInfo", "key": redirected], store: store, source: .chrome, jobs: jobs)
        XCTAssertEqual(info["found"] as? Bool, true)
        XCTAssertEqual(info["name"] as? String, "Cover_Letter.pdf")

        let got = NativeProtocol.handle(["op": "coverGet", "key": redirected], store: store, source: .chrome, jobs: jobs)
        XCTAssertEqual(got["found"] as? Bool, true)
        XCTAssertEqual(got["body"] as? String, "Fallback hit.")

        let box = CoverURLLog()
        let opened = NativeProtocol.handle(["op": "coverOpen", "key": redirected], store: store, source: .chrome, jobs: jobs, openResume: { url in
            box.urls.append(url)
            return true
        })
        XCTAssertEqual(opened["ok"] as? Bool, true)
        XCTAssertEqual(box.urls.count, 1)
        XCTAssertEqual(jobs.findCalls, [redirected, redirected, redirected])

        // Ambiguous match or backend error returns found: false rather than failing the cover read.
        let ambiguous = MockCoverJobsBackend { url in
            try decodeJobMatch("""
            {"url":"\(url)","matches":2,"ambiguous":true}
            """)
        }
        XCTAssertEqual(NativeProtocol.handle(["op": "coverGet", "key": redirected], store: store, source: .chrome, jobs: ambiguous)["found"] as? Bool, false)

        let failing = MockCoverJobsBackend { _ in throw BankError("agent unavailable") }
        XCTAssertEqual(NativeProtocol.handle(["op": "coverGet", "key": redirected], store: store, source: .chrome, jobs: failing)["found"] as? Bool, false)
    }

    func testNativeProtocolBoundsSlowFallbackLookup() throws {
        let store = BankStore(directory: try tempDir(self))
        let letters = CoverStore(directory: store.directory.appendingPathComponent("letters", isDirectory: true))
        _ = try letters.put(key: "gh:acme:1", name: "Cover_Letter.pdf", pdf: nil, body: "Slow fallback test.")

        let release = DispatchSemaphore(value: 0)
        defer { release.signal() }
        let slowJobs = MockCoverJobsBackend { url in
            _ = release.wait(timeout: .now() + 5)
            return try decodeJobMatch("""
            {"url":"\(url)","matches":1,"job":{"key":"gh:acme:1","company":"Acme","title":"Engineer","status":"digested","matched_on":"url"}}
            """)
        }

        let start = Date()
        let reply = NativeProtocol.handle(
            ["op": "coverGet", "key": "https://ats.slow.example/apply/1"],
            store: store,
            source: .chrome,
            jobs: slowJobs,
            coverFallbackTimeout: 0.1
        )
        let elapsed = Date().timeIntervalSince(start)
        XCTAssertEqual(reply["found"] as? Bool, false)
        XCTAssertLessThan(elapsed, 0.75, "fallback lookup must be strictly bounded")
    }
}
