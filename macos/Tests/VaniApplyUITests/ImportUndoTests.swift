import Foundation
import XCTest
@testable import VaniApply
import VaniApplyKit

@MainActor
final class ImportUndoTests: XCTestCase {
    private func folder() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("vani-import-undo-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    func testPrepareCommitAndUndoImportRestoresPriorBankAndIncrementsRev() async throws {
        let dir = try folder()
        let store = BankStore(directory: dir)
        let kept = Answer(key: "kept", labels: ["kept"], kind: .text, value: ["one"], sensitivity: .standard,
                          signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        let removed = Answer(key: "old", labels: ["old"], kind: .text, value: ["gone"], sensitivity: .standard,
                             signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        _ = try store.update {
            $0.answers["kept"] = kept
            $0.answers["old"] = removed
        }

        let model = AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false)
        let initialRev = model.snapshot.rev
        XCTAssertNil(model.undoImportSnapshot)

        let incomingFile = dir.appendingPathComponent("incoming.json")
        let updated = Answer(key: "kept", labels: ["kept"], kind: .text, value: ["two"], sensitivity: .standard,
                             signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        let added = Answer(key: "added", labels: ["added"], kind: .text, value: ["three"], sensitivity: .standard,
                           signatures: [], uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
        try Editing.exportData(Bank(answers: ["kept": updated, "added": added])).write(to: incomingFile)

        // Prepare does not write to the store.
        let pending = await model.prepareImport(from: incomingFile)
        XCTAssertNotNil(pending)
        XCTAssertEqual(model.snapshot.rev, initialRev)
        XCTAssertEqual(pending?.diff.added, 1)
        XCTAssertEqual(pending?.diff.updated, 1)
        XCTAssertEqual(pending?.diff.removed, 1)
        XCTAssertEqual(pending?.diff.unchanged, 0)

        // Commit writes incoming bank and retains prior snapshot.
        let committed = await model.commitImport(pending!)
        XCTAssertTrue(committed)
        XCTAssertEqual(model.snapshot.rev, initialRev + 1)
        XCTAssertEqual(model.snapshot.bank.answers["kept"]?.value, ["two"])
        XCTAssertEqual(model.snapshot.bank.answers["added"]?.value, ["three"])
        XCTAssertNil(model.snapshot.bank.answers["old"])
        XCTAssertEqual(model.undoImportSnapshot?.rev, initialRev)

        // Undo restores prior answers and increments revision cleanly.
        let undone = await model.undoImport()
        XCTAssertTrue(undone)
        XCTAssertEqual(model.snapshot.rev, initialRev + 2)
        XCTAssertEqual(model.snapshot.bank.answers["kept"]?.value, ["one"])
        XCTAssertEqual(model.snapshot.bank.answers["old"]?.value, ["gone"])
        XCTAssertNil(model.snapshot.bank.answers["added"])
        XCTAssertNil(model.undoImportSnapshot)
    }
}
