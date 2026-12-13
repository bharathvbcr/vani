import Foundation
import XCTest
@testable import VaniApplyKit

private final class StubLedgerLookup: LegacyWorkdayLedgerLookup, @unchecked Sendable {
    let handler: @Sendable (String) throws -> JobMatch
    var queried: [String] = []
    private let lock = NSLock()

    init(_ handler: @escaping @Sendable (String) throws -> JobMatch) {
        self.handler = handler
    }

    func findLegacyWorkday(url: String) throws -> JobMatch {
        lock.lock()
        queried.append(url)
        lock.unlock()
        return try handler(url)
    }
}

final class LegacyWorkdayMigrationTests: XCTestCase {
    private let w = "https://acme.wd5.myworkdayjobs.com"

    private func pdf(_ fill: UInt8 = 0x41) -> Data {
        var d = Data("%PDF-1.4\n".utf8)
        d.append(Data(repeating: fill, count: 1024))
        return d
    }

    private func reviewAnswer(key: String, postingKey: String) -> Answer {
        Answer(
            key: key,
            labels: [key],
            kind: .textarea,
            value: [String(repeating: "a", count: 320)],
            sensitivity: .standard,
            signatures: [],
            uses: 1,
            fills: 0,
            updatedAt: "2026-10-01T12:00:00.000Z",
            review: true,
            postingKey: postingKey
        )
    }

    func testSingleMatchReKeysResumeAndReviewAnswer() throws {
        let dir = try tempDir(self)
        let bankStore = BankStore(directory: dir)
        let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))

        let legacyKey = "\(w)/careers/job/Designer"
        let fullKey = "\(w)/careers/job/JR-1001/Designer"
        let data = pdf(0x41)
        _ = try resumes.put(key: legacyKey, name: "Resume_Designer.pdf", data: data)
        _ = try bankStore.update { bank in
            bank.answers["why this role"] = reviewAnswer(key: "why this role", postingKey: legacyKey)
        }

        let ledger = StubLedgerLookup { url in
            XCTAssertEqual(url, legacyKey)
            return JobMatch(url: url, matches: 1, postingKey: fullKey)
        }

        let outcome = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: ledger)
        guard case .completed(let marker) = outcome else {
            return XCTFail("expected completed, got \(outcome)")
        }
        XCTAssertEqual(marker.migratedResumes, 1)
        XCTAssertEqual(marker.quarantinedResumes, 0)
        XCTAssertEqual(marker.migratedAnswers, 1)
        XCTAssertEqual(marker.quarantinedAnswers, 0)
        XCTAssertTrue(LegacyWorkdayMigration.hasCompleted(in: dir))

        // Resume moved to full posting key and matches directly.
        XCTAssertNil(try resumes.info(key: legacyKey))
        let migratedResume = try XCTUnwrap(try resumes.get(key: fullKey))
        XCTAssertEqual(migratedResume.data, data)
        XCTAssertNil(migratedResume.entry.reuseOnly)
        XCTAssertEqual(ResumeStore.match(urls: ["\(w)/en-US/careers/job/Austin-TX/JR-1001/Designer/apply"],
                                         listed: try resumes.catalog())?.key, fullKey)

        // Review answer re-keyed to full posting key without reuseOnly.
        let migratedAnswer = try XCTUnwrap(try bankStore.read().bank.answers["why this role"])
        XCTAssertEqual(migratedAnswer.postingKey, fullKey)
        XCTAssertNil(migratedAnswer.reuseOnly)
    }

    func testMultiMatchAndZeroMatchQuarantineEntriesAsReuseOnly() throws {
        let dir = try tempDir(self)
        let bankStore = BankStore(directory: dir)
        let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))

        let multiKey = "\(w)/careers/job/Engineer"
        let zeroKey = "\(w)/careers/job/UntrackedRole"
        _ = try resumes.put(key: multiKey, name: "Resume_Eng.pdf", data: pdf(0x41))
        _ = try resumes.put(key: zeroKey, name: "Resume_Untracked.pdf", data: pdf(0x42))
        _ = try bankStore.update { bank in
            bank.answers["project essay"] = reviewAnswer(key: "project essay", postingKey: multiKey)
            bank.answers["motivation essay"] = reviewAnswer(key: "motivation essay", postingKey: zeroKey)
        }

        let ledger = StubLedgerLookup { url in
            if url == multiKey {
                return JobMatch(url: url, matches: 2, ambiguous: true)
            }
            return JobMatch(url: url, matches: 0)
        }

        let outcome = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: ledger)
        guard case .completed(let marker) = outcome else {
            return XCTFail("expected completed, got \(outcome)")
        }
        XCTAssertEqual(marker.migratedResumes, 0)
        XCTAssertEqual(marker.quarantinedResumes, 2)
        XCTAssertEqual(marker.migratedAnswers, 0)
        XCTAssertEqual(marker.quarantinedAnswers, 2)

        // Quarantined resumes stay at legacy keys with reuseOnly = true, never auto-matched or deleted via NativeProtocol.
        XCTAssertEqual(try resumes.info(key: multiKey)?.reuseOnly, true)
        XCTAssertEqual(try resumes.info(key: zeroKey)?.reuseOnly, true)
        XCTAssertNil(ResumeStore.match(urls: ["\(w)/careers/job/JR-1001/Engineer"], listed: try resumes.catalog()))
        XCTAssertNil(ResumeStore.match(urls: [multiKey], listed: try resumes.catalog()))
        let getReply = NativeProtocol.handle(["op": "resumeGet", "key": multiKey], store: bankStore, source: .chrome)
        XCTAssertEqual(getReply["found"] as? Bool, false)
        let delReply = NativeProtocol.handle(["op": "resumeDelete", "key": multiKey], store: bankStore, source: .chrome)
        XCTAssertEqual(delReply["removed"] as? Bool, false)
        XCTAssertNotNil(try resumes.info(key: multiKey), "quarantined legacy binding must not be deleted by a remove action")

        // Quarantined review answers stay at legacy keys with reuseOnly = true.
        let bank = try bankStore.read().bank
        XCTAssertEqual(bank.answers["project essay"]?.postingKey, multiKey)
        XCTAssertEqual(bank.answers["project essay"]?.reuseOnly, true)
        XCTAssertEqual(bank.answers["motivation essay"]?.postingKey, zeroKey)
        XCTAssertEqual(bank.answers["motivation essay"]?.reuseOnly, true)
    }

    func testExistingFullPostingKeyIsNeverOverwritten() throws {
        let dir = try tempDir(self)
        let bankStore = BankStore(directory: dir)
        let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))

        let legacyKey = "\(w)/careers/job/Designer"
        let fullKey = "\(w)/careers/job/JR-1001/Designer"
        let legacyData = pdf(0x41)
        let existingData = pdf(0x42)
        _ = try resumes.put(key: legacyKey, name: "Resume_Legacy.pdf", data: legacyData)
        _ = try resumes.put(key: fullKey, name: "Resume_Current.pdf", data: existingData)

        let ledger = StubLedgerLookup { url in
            JobMatch(url: url, matches: 1, postingKey: fullKey)
        }

        let outcome = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: ledger)
        guard case .completed(let marker) = outcome else {
            return XCTFail("expected completed, got \(outcome)")
        }
        XCTAssertEqual(marker.migratedResumes, 0)
        XCTAssertEqual(marker.quarantinedResumes, 1)

        let kept = try XCTUnwrap(try resumes.get(key: fullKey))
        XCTAssertEqual(kept.entry.name, "Resume_Current.pdf")
        XCTAssertEqual(kept.data, existingData)
        XCTAssertEqual(try resumes.info(key: legacyKey)?.reuseOnly, true)
    }

    func testLedgerUnavailableAbortsWithoutMutatingOrWritingMarker() throws {
        let dir = try tempDir(self)
        let bankStore = BankStore(directory: dir)
        let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))

        let legacyKey = "\(w)/careers/job/Designer"
        _ = try resumes.put(key: legacyKey, name: "Resume_Designer.pdf", data: pdf())
        _ = try bankStore.update { bank in
            bank.answers["why this role"] = reviewAnswer(key: "why this role", postingKey: legacyKey)
        }

        let failing = StubLedgerLookup { _ in throw BankError("ledger unavailable") }
        let out1 = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: failing)
        guard case .ledgerUnavailable = out1 else {
            return XCTFail("expected ledgerUnavailable, got \(out1)")
        }
        XCTAssertFalse(LegacyWorkdayMigration.hasCompleted(in: dir))
        XCTAssertNil(try resumes.info(key: legacyKey)?.reuseOnly)
        XCTAssertNil(try bankStore.read().bank.answers["why this role"]?.reuseOnly)

        // Torn ledger also aborts without mutating or writing marker.
        let torn = StubLedgerLookup { url in JobMatch(url: url, matches: 1, postingKey: "\(w)/careers/job/JR-1001/Designer", torn: true) }
        let out2 = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: torn)
        guard case .ledgerUnavailable = out2 else {
            return XCTFail("expected ledgerUnavailable for torn ledger, got \(out2)")
        }
        XCTAssertFalse(LegacyWorkdayMigration.hasCompleted(in: dir))
    }

    func testMigrationIsIdempotentAcrossReruns() throws {
        let dir = try tempDir(self)
        let bankStore = BankStore(directory: dir)
        let resumes = ResumeStore(directory: dir.appendingPathComponent("resumes", isDirectory: true))

        let legacyKey = "\(w)/careers/job/Designer"
        let fullKey = "\(w)/careers/job/JR-1001/Designer"
        _ = try resumes.put(key: legacyKey, name: "Resume_Designer.pdf", data: pdf())
        _ = try bankStore.update { bank in
            bank.answers["why this role"] = reviewAnswer(key: "why this role", postingKey: legacyKey)
        }

        let ledger = StubLedgerLookup { url in JobMatch(url: url, matches: 1, postingKey: fullKey) }
        _ = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: ledger)
        let revAfterFirst = try bankStore.read().rev
        XCTAssertEqual(ledger.queried, [legacyKey])

        // Second run skips immediately via completion marker without querying ledger or bumping rev.
        let second = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: ledger)
        XCTAssertEqual(second, .alreadyCompleted)
        XCTAssertEqual(ledger.queried.count, 1)
        XCTAssertEqual(try bankStore.read().rev, revAfterFirst)

        // Even if the marker were deleted, re-running on already-migrated state is a no-op.
        try FileManager.default.removeItem(at: LegacyWorkdayMigration.markerURL(in: dir))
        let third = try LegacyWorkdayMigration.run(bankStore: bankStore, resumeStore: resumes, ledger: ledger)
        guard case .completed(let marker) = third else {
            return XCTFail("expected completed, got \(third)")
        }
        XCTAssertEqual(marker.migratedResumes, 0)
        XCTAssertEqual(marker.quarantinedResumes, 0)
        XCTAssertEqual(marker.migratedAnswers, 0)
        XCTAssertEqual(marker.quarantinedAnswers, 0)
        XCTAssertEqual(try bankStore.read().rev, revAfterFirst)
    }
}
