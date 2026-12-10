import Foundation
import XCTest
@testable import VaniApplyKit

final class BankDiffTests: XCTestCase {
    func testIdenticalBanksReportOnlyUnchanged() {
        let bank = Bank(answers: [
            "first name": answer("first name", "Ada"),
            "city": answer("city", "Boston"),
        ])
        let diff = BankDiff.compare(current: bank, incoming: bank)
        XCTAssertEqual(diff.added, 0)
        XCTAssertEqual(diff.updated, 0)
        XCTAssertEqual(diff.unchanged, 2)
        XCTAssertEqual(diff.removed, 0)
        XCTAssertEqual(diff.currentTotal, 2)
        XCTAssertEqual(diff.incomingTotal, 2)
        XCTAssertFalse(diff.settingsChanged)
        XCTAssertFalse(diff.hasChanges)
    }

    func testCountsAddedUpdatedUnchangedAndRemoved() {
        let current = Bank(answers: [
            "keep": answer("keep", "same"),
            "change": answer("change", "old"),
            "drop": answer("drop", "gone"),
        ])
        let incoming = Bank(answers: [
            "keep": answer("keep", "same"),
            "change": answer("change", "new"),
            "add": answer("add", "fresh"),
        ], settings: Settings(captureSelfId: true, disabledHosts: ["jobs.example.com"]))

        let diff = BankDiff.compare(current: current, incoming: incoming)
        XCTAssertEqual(diff.addedKeys, ["add"])
        XCTAssertEqual(diff.updatedKeys, ["change"])
        XCTAssertEqual(diff.unchangedKeys, ["keep"])
        XCTAssertEqual(diff.removedKeys, ["drop"])
        XCTAssertEqual(diff.added, 1)
        XCTAssertEqual(diff.updated, 1)
        XCTAssertEqual(diff.unchanged, 1)
        XCTAssertEqual(diff.removed, 1)
        XCTAssertEqual(diff.currentTotal, 3)
        XCTAssertEqual(diff.incomingTotal, 3)
        XCTAssertTrue(diff.settingsChanged)
        XCTAssertTrue(diff.hasChanges)
    }

    func testNonSensitiveKeysExcludeSelfIDAndSecret() {
        let selfIdOld = Answer(key: "gender", labels: ["gender"], kind: .select, value: ["A"], sensitivity: .selfID,
                               signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        let selfIdNew = Answer(key: "gender", labels: ["gender"], kind: .select, value: ["B"], sensitivity: .selfID,
                               signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        let selfIdAdded = Answer(key: "veteran status", labels: ["veteran status"], kind: .select, value: ["No"], sensitivity: .selfID,
                                 signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        let selfIdRemoved = Answer(key: "disability", labels: ["disability"], kind: .select, value: ["No"], sensitivity: .selfID,
                                   signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)

        let current = Bank(answers: [
            "gender": selfIdOld,
            "disability": selfIdRemoved,
            "city": answer("city", "Boston"),
        ])
        let incoming = Bank(answers: [
            "gender": selfIdNew,
            "veteran status": selfIdAdded,
            "city": answer("city", "Seattle"),
            "website": answer("website", "https://example.com"),
        ])

        let diff = BankDiff.compare(current: current, incoming: incoming)
        XCTAssertEqual(diff.added, 2)
        XCTAssertEqual(diff.updated, 2)
        XCTAssertEqual(diff.removed, 1)
        XCTAssertEqual(diff.nonSensitiveAddedKeys, ["website"])
        XCTAssertEqual(diff.nonSensitiveUpdatedKeys, ["city"])
        XCTAssertEqual(diff.nonSensitiveRemovedKeys, [])
    }
}
