import Foundation
import XCTest
@testable import VaniApplyKit

private final class OpenedCoverLog: @unchecked Sendable {
    var urls: [URL] = []
}

/// CoverBinding tests: multi-URL binding under canonical posting URL keys, content-addressed file reuse,
/// Workday normalization parity against `extension/test/vectors/joburl.json`, skipped non-http(s) addresses,
/// store write failures, and NativeProtocol coverOp round-trips.
final class CoverBindingTests: XCTestCase {
    private let posting = "https://boards.greenhouse.io/acme/jobs/123"
    private let apply = "https://boards.greenhouse.io/acme/jobs/123/application"
    private let other = "https://jobs.lever.co/acme/abc-def"

    private func pdf(_ size: Int = 512, fill: UInt8 = 0x41) -> Data {
        var d = Data("%PDF-1.4\n".utf8)
        d.append(Data(repeating: fill, count: max(0, size - d.count)))
        return d
    }

    private struct Rig {
        let store: BankStore
        let letters: CoverStore
    }

    private func rig() throws -> Rig {
        let dir = try tempDir(self)
        return Rig(
            store: BankStore(directory: dir),
            letters: CoverStore(directory: dir.appendingPathComponent("letters", isDirectory: true))
        )
    }

    private func coverEvents(_ store: BankStore) throws -> [ActivityEntry] {
        try store.recentActivity().filter { $0.event == .cover }
    }

    func testPostingAndApplicationAddressesAreBothBoundAndShareContentAddressedFiles() throws {
        let r = try rig()
        let targets = CoverBinding.targets(url: posting, applyURL: apply)
        XCTAssertEqual(targets.keys, [
            try XCTUnwrap(ResumePageKey.postingKey(posting)),
            try XCTUnwrap(ResumePageKey.postingKey(apply)),
        ])
        XCTAssertEqual(targets.skipped, [])
        XCTAssertFalse(targets.sameKey)

        let data = pdf()
        let body = "Dear Acme hiring team, I am excited to apply for this role."
        let out = try CoverBinding.bindUsed(
            name: "Cover_Letter.pdf",
            pdf: data,
            body: body,
            targets: targets,
            letters: r.letters,
            store: r.store
        )
        XCTAssertEqual(out.bound.map(\.key), targets.keys)
        XCTAssertEqual(out.failures, [])

        // Both URLs resolve via CoverStore and NativeProtocol coverInfo/coverGet/coverOpen.
        let opened = OpenedCoverLog()
        for key in targets.keys {
            let got = try XCTUnwrap(try r.letters.get(key: key), key)
            XCTAssertEqual(got.pdf, data)
            XCTAssertEqual(got.body, body)

            let info = NativeProtocol.handle(["op": "coverInfo", "key": key], store: r.store, source: .chrome)
            XCTAssertEqual(info["found"] as? Bool, true)
            XCTAssertEqual(info["name"] as? String, "Cover_Letter.pdf")
            XCTAssertEqual(info["bytes"] as? Int, data.count)
            XCTAssertEqual(info["textBytes"] as? Int, Data(body.utf8).count)
            XCTAssertNil(info["pdf"])
            XCTAssertNil(info["body"])

            let full = NativeProtocol.handle(["op": "coverGet", "key": key], store: r.store, source: .chrome)
            XCTAssertEqual(full["found"] as? Bool, true)
            XCTAssertEqual(full["body"] as? String, body)
            XCTAssertEqual(Data(base64Encoded: full["pdf"] as? String ?? ""), data)

            let preview = NativeProtocol.handle(["op": "coverOpen", "key": key], store: r.store, source: .chrome, openResume: { url in
                opened.urls.append(url)
                return true
            })
            XCTAssertEqual(preview["ok"] as? Bool, true)
            XCTAssertNil(preview["pdf"])
        }
        XCTAssertEqual(opened.urls.count, 2)

        // Content-addressed deduplication: only one .pdf and one .txt on disk for both keys.
        let files = try FileManager.default.contentsOfDirectory(atPath: r.letters.directory.path)
        XCTAssertEqual(files.filter { $0.hasSuffix(".pdf") }.count, 1)
        XCTAssertEqual(files.filter { $0.hasSuffix(".txt") }.count, 1)

        // Single .cover activity entry with chosen: 1 and no text/filename/URL leakage.
        let events = try coverEvents(r.store)
        XCTAssertEqual(events.count, 1)
        let event = try XCTUnwrap(events.first)
        XCTAssertEqual(event.source, .app)
        XCTAssertEqual(event.counts, ["chosen": 1])
        XCTAssertNil(event.host)
        let encoded = String(decoding: try JSONEncoder().encode(events), as: UTF8.self)
        XCTAssertFalse(encoded.contains("Dear Acme"))
        XCTAssertFalse(encoded.contains("Cover_Letter"))
        XCTAssertFalse(encoded.contains("greenhouse"))

        let note = CoverBinding.note(for: out, targets: targets, version: 2)
        XCTAssertEqual(note, "v2 is the letter the browser may attach.")
    }

    func testWorkdayVectorsMatchCanonicalPostingKeyAndCollapsePostingAndApplyURLs() throws {
        struct VectorFile: Decodable {
            struct WorkdayCase: Decodable {
                let `in`: String
                let out: String
            }
            let workday_cases: [WorkdayCase]
        }
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("extension/test/vectors/joburl.json")
        let vectors = try JSONDecoder().decode(VectorFile.self, from: Data(contentsOf: url))
        XCTAssertGreaterThan(vectors.workday_cases.count, 10)
        for c in vectors.workday_cases {
            let t = CoverBinding.targets(url: c.in, applyURL: nil)
            XCTAssertEqual(t.keys, [c.out], c.in)
            XCTAssertEqual(t.skipped, [], c.in)
        }

        let r = try rig()
        let wdPosting = "https://acme.wd5.myworkdayjobs.com/careers/details/Senior-Software-Engineer_JR123"
        let wdApply = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/Austin-TX/Senior-Software-Engineer_JR123/apply/applyManually?utm_source=x"
        let targets = CoverBinding.targets(url: wdPosting, applyURL: wdApply)
        XCTAssertTrue(targets.sameKey)
        XCTAssertEqual(targets.keys, ["https://acme.wd5.myworkdayjobs.com/careers/job/Senior-Software-Engineer_JR123"])

        let out = try CoverBinding.bindUsed(
            pdf: pdf(),
            body: "Workday cover letter body.",
            targets: targets,
            letters: r.letters,
            store: r.store
        )
        XCTAssertEqual(out.bound.count, 1)
        XCTAssertEqual(
            CoverBinding.note(for: out, targets: targets, version: 1),
            "v1 is the letter the browser may attach."
        )

        let canonicalKey = try XCTUnwrap(ResumePageKey.postingKey(wdApply))
        let full = NativeProtocol.handle(["op": "coverGet", "key": canonicalKey], store: r.store, source: .chrome)
        XCTAssertEqual(full["found"] as? Bool, true)
        XCTAssertEqual(full["body"] as? String, "Workday cover letter body.")
    }

    func testLinkedInVectorsMatchCanonicalPostingKeyAndCollapseSplitPaneURLs() throws {
        struct VectorFile: Decodable {
            struct LinkedInCase: Decodable {
                let `in`: String
                let out: String
            }
            let linkedin_cases: [LinkedInCase]
        }
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("extension/test/vectors/joburl.json")
        let vectors = try JSONDecoder().decode(VectorFile.self, from: Data(contentsOf: url))
        XCTAssertGreaterThan(vectors.linkedin_cases.count, 10)
        for c in vectors.linkedin_cases {
            let t = CoverBinding.targets(url: c.in, applyURL: nil)
            XCTAssertEqual(t.keys, [c.out], c.in)
            XCTAssertEqual(t.skipped, [], c.in)
        }

        let viewURL = "https://www.linkedin.com/jobs/view/4489148114/"
        let splitPaneURL = "https://www.linkedin.com/jobs/search/?currentJobId=4489148114&keywords=engineer"
        let targets = CoverBinding.targets(url: viewURL, applyURL: splitPaneURL)
        XCTAssertTrue(targets.sameKey)
        XCTAssertEqual(targets.keys, ["https://www.linkedin.com/jobs/view/4489148114"])
    }

    func testSkippedNonHTTPAddressAndPartialStoreFullFailureAreReported() throws {
        let r = try rig()
        let skippedTargets = CoverBinding.targets(url: posting, applyURL: "mailto:jobs@example.invalid")
        XCTAssertEqual(skippedTargets.keys, [try XCTUnwrap(ResumePageKey.postingKey(posting))])
        XCTAssertEqual(skippedTargets.skipped.count, 1)
        XCTAssertTrue(skippedTargets.skipped[0].contains("application page"), skippedTargets.skipped[0])
        XCTAssertTrue(skippedTargets.skipped[0].contains("cover letter"), skippedTargets.skipped[0])

        let out1 = try CoverBinding.bindUsed(
            pdf: nil,
            body: "Text-only cover letter.",
            targets: skippedTargets,
            letters: r.letters,
            store: r.store
        )
        let note1 = CoverBinding.note(for: out1, targets: skippedTargets, version: 3)
        XCTAssertTrue(note1.hasPrefix("v3 is the letter the browser may attach under 1 address of this job."), note1)
        XCTAssertTrue(note1.contains("The application page has no address"), note1)

        // Fill store to maxEntries - 1, then bind two new keys -> 1 succeeds, 1 fails with "full".
        let r2 = try rig()
        for i in 0..<(CoverStore.maxEntries - 1) {
            _ = try r2.letters.put(key: "https://example.invalid/job/\(i)", name: "Cover_Letter.pdf", pdf: nil, body: "filler \(i)")
        }
        let pair = CoverBinding.targets(url: posting, applyURL: other)
        let out2 = try CoverBinding.bindUsed(
            pdf: pdf(),
            body: "Partial bind letter.",
            targets: pair,
            letters: r2.letters,
            store: r2.store
        )
        XCTAssertEqual(out2.bound.map(\.key), [pair.keys[0]])
        XCTAssertEqual(out2.failures.map(\.key), [pair.keys[1]])
        XCTAssertEqual(out2.failures.first?.code, "full")
        XCTAssertEqual(try coverEvents(r2.store).count, 1)
        let note2 = CoverBinding.note(for: out2, targets: pair, version: 1)
        XCTAssertTrue(note2.contains("One address was not saved:"), note2)
    }

    func testNoValidHTTPAddressRefusesBindAndLeavesStoreAndActivityUnchanged() throws {
        let r = try rig()
        let empty = CoverBinding.targets(url: nil, applyURL: "   ")
        XCTAssertEqual(empty.keys, [])
        XCTAssertEqual(empty.skipped, [])
        XCTAssertThrowsError(try CoverBinding.bindUsed(pdf: pdf(), body: "Body", targets: empty, letters: r.letters, store: r.store)) {
            XCTAssertEqual(($0 as? CoverStore.Failure)?.code, "bad_request")
        }

        let badSchemes = CoverBinding.targets(url: "mailto:jobs@example.invalid", applyURL: "ftp://example.invalid/job/1")
        XCTAssertEqual(badSchemes.keys, [])
        XCTAssertEqual(badSchemes.skipped.count, 2)
        XCTAssertThrowsError(try CoverBinding.bindUsed(pdf: pdf(), body: "Body", targets: badSchemes, letters: r.letters, store: r.store)) {
            XCTAssertEqual(($0 as? CoverStore.Failure)?.code, "bad_request")
        }

        XCTAssertFalse(FileManager.default.fileExists(atPath: r.letters.directory.appendingPathComponent("index.json").path))
        XCTAssertEqual(try coverEvents(r.store).count, 0)
    }

    /// The twin of extension/test/cover-binding-vectors.test.ts: the keys a used letter is bound under are the
    /// keys the extension asks coverGet with, for the same addresses.
    func testBindingKeysMatchTheSharedCoverVectors() throws {
        struct VectorFile: Decodable {
            struct Case: Decodable {
                let name: String
                let url: String?
                let applyURL: String?
                let keys: [String]
                let skipped: Int
                let pages: [String]
            }
            let cases: [Case]
        }
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("extension/test/vectors/cover-binding.json")
        let vectors = try JSONDecoder().decode(VectorFile.self, from: Data(contentsOf: url))
        XCTAssertGreaterThanOrEqual(vectors.cases.count, 5, "vector file looks truncated")
        for c in vectors.cases {
            let t = CoverBinding.targets(url: c.url, applyURL: c.applyURL)
            XCTAssertEqual(t.keys, c.keys, c.name)
            XCTAssertEqual(t.skipped.count, c.skipped, c.name)
            for page in c.pages {
                let key = try XCTUnwrap(ResumePageKey.postingKey(page), "\(c.name): \(page)")
                XCTAssertTrue(c.keys.contains(key), "\(c.name): \(page) reduces to \(key)")
            }
        }
    }
}
