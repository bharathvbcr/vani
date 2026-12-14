import Foundation
import SQLite3
import XCTest
@testable import VaniApplyKit

final class SQLiteBankStoreTests: XCTestCase {
    func testSchemaCreationAndEmptyRead() throws {
        let dir = try tempDir(self).appendingPathComponent("sqlite_test")
        let store = try SQLiteBankStore(directory: dir)
        let snap = try store.read()
        XCTAssertEqual(snap.rev, 0)
        XCTAssertEqual(snap.bank.answers.count, 0)
        XCTAssertFalse(snap.bank.settings.captureSelfId)
    }

    func testAutomaticMigrationFromBankJSON() throws {
        let dir = try tempDir(self).appendingPathComponent("mig_test")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let jsonURL = dir.appendingPathComponent("bank.json")

        // Write a legacy bank.json file
        let legacyBank = Bank(
            answers: [
                "full_name": Answer(key: "full_name", labels: ["name"], kind: .text, value: ["Ada Lovelace"], sensitivity: .standard, signatures: ["sig:1"], uses: 2, fills: 1, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
            ],
            settings: Settings(captureSelfId: true, disabledHosts: ["ignore.example"])
        )
        struct Stored: Codable {
            let rev: Int
            let bank: Bank
        }
        let enc = JSONEncoder()
        let data = try enc.encode(Stored(rev: 7, bank: legacyBank))
        try data.write(to: jsonURL)

        // Opening SQLiteBankStore should automatically migrate from bank.json
        let store = try SQLiteBankStore(directory: dir)
        let snap = try store.read()
        XCTAssertEqual(snap.rev, 7)
        XCTAssertTrue(snap.bank.settings.captureSelfId)
        XCTAssertEqual(snap.bank.settings.disabledHosts, ["ignore.example"])
        XCTAssertEqual(snap.bank.answers["full_name"]?.value, ["Ada Lovelace"])
        XCTAssertEqual(snap.bank.answers["full_name"]?.signatures, ["sig:1"])
    }

    func testGranularPatchUpsertAndDelete() throws {
        let dir = try tempDir(self).appendingPathComponent("patch_test")
        let store = try SQLiteBankStore(directory: dir)

        let a1 = Answer(key: "city", labels: ["location"], kind: .text, value: ["London"], sensitivity: .standard, signatures: ["gh:city"], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        let a2 = Answer(key: "secret_ssn", labels: ["ssn"], kind: .text, value: ["000-00-0000"], sensitivity: .secret, signatures: [], uses: 0, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", review: false)

        let res = try store.patch(upsert: [a1, a2], deleteKeys: [])
        XCTAssertEqual(res.rev, 1)
        XCTAssertEqual(res.droppedSecret, 1) // secret is dropped

        let snap1 = try store.read()
        XCTAssertEqual(snap1.bank.answers.count, 1)
        XCTAssertEqual(snap1.bank.answers["city"]?.value, ["London"])

        // Delete key
        let res2 = try store.patch(upsert: [], deleteKeys: ["city"])
        XCTAssertEqual(res2.rev, 2)
        let snap2 = try store.read()
        XCTAssertEqual(snap2.bank.answers.count, 0)
    }

    private func row(_ key: String, labels: [String] = [], value: String = "v") -> Answer {
        Answer(key: key, labels: labels, kind: .text, value: [value], sensitivity: .standard, signatures: [], uses: 0, fills: 0,
               updatedAt: "2026-01-01T00:00:00.000Z", review: false)
    }

    func testReadLoadsEveryAnswerRow() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("full_map"))
        let keys = ["a_key", "b_key", "it's_key", "c_key"]
        _ = try store.patch(upsert: keys.map { row($0, value: "v-\($0)") }, deleteKeys: [])
        let answers = try store.read().bank.answers
        XCTAssertEqual(Set(answers.keys), Set(keys))
        for k in keys { XCTAssertEqual(answers[k]?.value, ["v-\(k)"]) }
    }

    func testResyncReplacesRowsAndSetsRevision() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("resync"))
        _ = try store.patch(upsert: [row("stale_row")], deleteKeys: [])
        let bank = Bank(answers: ["fresh_row": row("fresh_row", labels: ["l"])], settings: Settings(captureSelfId: true, disabledHosts: ["h.example"]))
        try store.resync(Snapshot(rev: 7, bank: bank))
        let snap = try store.read()
        XCTAssertEqual(snap.rev, 7)
        XCTAssertEqual(Array(snap.bank.answers.keys), ["fresh_row"])
        XCTAssertEqual(snap.bank.answers["fresh_row"]?.labels, ["l"])
        XCTAssertEqual(snap.bank.settings.disabledHosts, ["h.example"])
        // Rev 7 is now the base for a patch.
        XCTAssertEqual(try store.patch(upsert: [], deleteKeys: [], baseRev: 7).rev, 8)
    }

    func testResyncKeepsInt32Max() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("max"))
        let max = Int(Int32.max)
        let row = Answer(key: "role title", labels: ["role title"], kind: .text, value: ["engineer"], sensitivity: .standard,
                         signatures: [], uses: max, fills: max, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        try store.resync(Snapshot(rev: 2, bank: Bank(answers: [row.key: row])))
        let snap = try store.read()
        XCTAssertEqual(snap.bank.answers["role title"]?.uses, max)
        XCTAssertEqual(snap.bank.answers["role title"]?.fills, max)
    }

    /// A snapshot that bypasses count() must not trap in sqlite3_bind_int. The unfit row is skipped and logged.
    func testResyncSkipsCounterPastInt32Max() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("skip"))
        let huge = Int(Int32.max) + 1
        let overflow = Answer(key: "overflow row", labels: ["overflow row"], kind: .text, value: ["skipped-row"], sensitivity: .standard,
                              signatures: [], uses: huge, fills: 1, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        let kept = Answer(key: "kept row", labels: ["kept row"], kind: .text, value: ["kept-row"], sensitivity: .standard,
                          signatures: [], uses: 4, fills: 2, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        let sentence = "vani: bank.sqlite mirror skipped a row whose counter does not fit; bank.json is unaffected\n"
        let err = try captureStderr {
            try store.resync(Snapshot(rev: 4, bank: Bank(answers: [overflow.key: overflow, kept.key: kept])))
        }
        XCTAssertEqual(err, sentence)
        let snap = try store.read()
        XCTAssertEqual(snap.rev, 4)
        XCTAssertNil(snap.bank.answers["overflow row"])
        XCTAssertEqual(snap.bank.answers["kept row"]?.value, ["kept-row"])
        XCTAssertEqual(snap.bank.answers["kept row"]?.uses, 4)
        XCTAssertEqual(snap.bank.answers["kept row"]?.fills, 2)

        let fixed = Answer(key: "overflow row", labels: ["overflow row"], kind: .text, value: ["now-kept"], sensitivity: .standard,
                           signatures: [], uses: 1, fills: 1, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        try store.resync(Snapshot(rev: 5, bank: Bank(answers: [fixed.key: fixed, kept.key: kept])))
        let again = try store.read()
        XCTAssertEqual(again.bank.answers["overflow row"]?.value, ["now-kept"])
        XCTAssertEqual(again.bank.answers["overflow row"]?.uses, 1)
        XCTAssertEqual(again.bank.answers["kept row"]?.uses, 4)
    }

    func testPatchSkipsCounterPastInt32MaxAndLaterPatchSaves() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("patch-skip"))
        let huge = Int(Int32.max) + 1
        let overflow = Answer(key: "overflow row", labels: ["overflow row"], kind: .text, value: ["skipped-row"], sensitivity: .standard,
                              signatures: [], uses: 2, fills: huge, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        let kept = Answer(key: "kept row", labels: ["kept row"], kind: .text, value: ["kept-row"], sensitivity: .standard,
                          signatures: [], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        let sentence = "vani: bank.sqlite mirror skipped a row whose counter does not fit; bank.json is unaffected\n"
        let err = try captureStderr {
            let res = try store.patch(upsert: [overflow, kept], deleteKeys: [])
            XCTAssertEqual(res.rev, 1)
            XCTAssertEqual(res.droppedSecret, 0)
        }
        XCTAssertEqual(err, sentence)
        let snap = try store.read()
        XCTAssertNil(snap.bank.answers["overflow row"])
        XCTAssertEqual(snap.bank.answers["kept row"]?.value, ["kept-row"])

        let fixed = Answer(key: "overflow row", labels: ["overflow row"], kind: .text, value: ["now-kept"], sensitivity: .standard,
                           signatures: [], uses: 2, fills: 3, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        XCTAssertEqual(try store.patch(upsert: [fixed], deleteKeys: []).rev, 2)
        let again = try store.read()
        XCTAssertEqual(again.bank.answers["overflow row"]?.value, ["now-kept"])
        XCTAssertEqual(again.bank.answers["overflow row"]?.fills, 3)
        XCTAssertEqual(again.bank.answers["kept row"]?.uses, 1)
    }

    func testDirectoryAndDatabaseFilePermissions() throws {
        let fm = FileManager.default
        let dir = try tempDir(self).appendingPathComponent("perms_test")
        let store = try SQLiteBankStore(directory: dir)

        let dirMode = try fm.attributesOfItem(atPath: dir.path)[.posixPermissions] as? Int
        XCTAssertEqual(dirMode, 0o700, "bank directory must be owner-only 0700")

        let dbMode = try fm.attributesOfItem(atPath: store.databaseURL.path)[.posixPermissions] as? Int
        XCTAssertEqual(dbMode, 0o600, "bank.sqlite must be owner-only 0600 after init")

        // Keep a second reader handle open during a write so SQLite keeps the
        // -wal and -shm sidecar files on disk after patch() closes its handle.
        var reader: OpaquePointer?
        XCTAssertEqual(sqlite3_open_v2(store.databaseURL.path, &reader, SQLITE_OPEN_READONLY, nil), SQLITE_OK)
        defer { if let reader { sqlite3_close(reader) } }

        _ = try store.patch(upsert: [row("city", labels: ["location"], value: "London")], deleteKeys: [])

        for suffix in ["", "-wal", "-shm"] {
            let path = store.databaseURL.path + suffix
            XCTAssertTrue(fm.fileExists(atPath: path), "expected \(path) to exist during active WAL session")
            let mode = try fm.attributesOfItem(atPath: path)[.posixPermissions] as? Int
            XCTAssertEqual(mode, 0o600, "\(path) must be owner-only 0600")
        }
    }

    func testApplyDeltaUpsertsDeletesAndUpdatesSettings() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("delta_test"))
        let a1 = Answer(key: "city", labels: ["city", "location"], kind: .text, value: ["London"], sensitivity: .standard,
                        signatures: ["s:city"], uses: 1, fills: 0, updatedAt: "2026-01-01T00:00:00.000Z", review: false)
        let a2 = Answer(key: "it's_role", labels: ["it's role"], kind: .text, value: ["Engineer"], sensitivity: .standard,
                        signatures: ["s:role"], uses: 2, fills: 1, updatedAt: "2026-01-01T00:00:00.000Z", review: false)

        XCTAssertEqual(
            try store.applyDelta(
                upsert: [a1, a2],
                deleteKeys: [],
                settings: Settings(captureSelfId: true, disabledHosts: ["jobs.example"]),
                expectedBaseRev: 0,
                targetRev: 1
            ),
            .applied
        )
        let snap1 = try store.read()
        XCTAssertEqual(snap1.rev, 1)
        XCTAssertTrue(snap1.bank.settings.captureSelfId)
        XCTAssertEqual(snap1.bank.settings.disabledHosts, ["jobs.example"])
        XCTAssertEqual(snap1.bank.answers["city"]?.labels, ["city", "location"])
        XCTAssertEqual(snap1.bank.answers["it's_role"]?.value, ["Engineer"])

        let updatedCity = Answer(key: "city", labels: ["town"], kind: .text, value: ["Paris"], sensitivity: .standard,
                                 signatures: ["s:paris"], uses: 3, fills: 2, updatedAt: "2026-01-02T00:00:00.000Z", review: false)
        XCTAssertEqual(
            try store.applyDelta(
                upsert: [updatedCity],
                deleteKeys: ["it's_role"],
                settings: nil,
                expectedBaseRev: 1,
                targetRev: 2
            ),
            .applied
        )
        let snap2 = try store.read()
        XCTAssertEqual(snap2.rev, 2)
        XCTAssertEqual(Set(snap2.bank.answers.keys), ["city"])
        XCTAssertEqual(snap2.bank.answers["city"]?.value, ["Paris"])
        XCTAssertEqual(snap2.bank.answers["city"]?.labels, ["town"])
        XCTAssertEqual(snap2.bank.answers["city"]?.signatures, ["s:paris"])
        XCTAssertTrue(snap2.bank.settings.captureSelfId, "nil settings must leave existing settings intact")
        XCTAssertEqual(snap2.bank.settings.disabledHosts, ["jobs.example"])
    }

    func testApplyDeltaReturnsDriftedOnRevisionMismatchWithoutModifyingRows() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("delta_drift"))
        XCTAssertEqual(
            try store.applyDelta(upsert: [row("keep_me", value: "v1")], deleteKeys: [], expectedBaseRev: 0, targetRev: 1),
            .applied
        )
        XCTAssertEqual(
            try store.applyDelta(upsert: [row("new_row", value: "v2")], deleteKeys: ["keep_me"], expectedBaseRev: 0, targetRev: 2),
            .drifted(actualRev: 1)
        )
        let snap = try store.read()
        XCTAssertEqual(snap.rev, 1)
        XCTAssertEqual(Set(snap.bank.answers.keys), ["keep_me"])
        XCTAssertEqual(snap.bank.answers["keep_me"]?.value, ["v1"])
    }

    func testPersistentConnectionReopensLazilyAfterReset() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("reopen"))
        XCTAssertEqual(
            try store.applyDelta(upsert: [row("first", value: "one")], deleteKeys: [], expectedBaseRev: 0, targetRev: 1),
            .applied
        )
        store.closeConnectionForTesting()
        XCTAssertEqual(
            try store.applyDelta(upsert: [row("second", value: "two")], deleteKeys: [], expectedBaseRev: 1, targetRev: 2),
            .applied
        )
        let snap = try store.read()
        XCTAssertEqual(snap.rev, 2)
        XCTAssertEqual(Set(snap.bank.answers.keys), ["first", "second"])
    }

    func testApplyDeltaBenchmarkOn1000AnswersBeatsResyncByOrderOfMagnitude() throws {
        let store = try SQLiteBankStore(directory: try tempDir(self).appendingPathComponent("bench_1000"))
        var answers: [String: Answer] = [:]
        answers.reserveCapacity(1000)
        for i in 0..<1000 {
            let key = String(format: "question_%04d", i)
            answers[key] = Answer(
                key: key,
                labels: ["label \(i) a", "label \(i) b"],
                kind: .text,
                value: ["answer value \(i)"],
                sensitivity: .standard,
                signatures: ["sig:\(i):1", "sig:\(i):2"],
                uses: i,
                fills: 0,
                updatedAt: "2026-01-01T00:00:00.000Z",
                review: false
            )
        }
        let fullSnap = Snapshot(rev: 1, bank: Bank(answers: answers))
        try store.resync(fullSnap)

        let resyncIterations = 3
        let resyncStart = Date()
        for i in 0..<resyncIterations {
            try store.resync(Snapshot(rev: 2 + i, bank: fullSnap.bank))
        }
        let avgResync = Date().timeIntervalSince(resyncStart) / Double(resyncIterations)

        var modified = try XCTUnwrap(answers["question_0500"])
        let deltaIterations = 10
        let baseRev = 1 + resyncIterations
        let deltaStart = Date()
        for i in 0..<deltaIterations {
            modified.value = ["updated answer value 500 (\(i))"]
            modified.uses += 1
            let deltaResult = try store.applyDelta(
                upsert: [modified],
                deleteKeys: [],
                settings: nil,
                expectedBaseRev: baseRev + i,
                targetRev: baseRev + i + 1
            )
            XCTAssertEqual(deltaResult, .applied)
        }
        let avgDelta = Date().timeIntervalSince(deltaStart) / Double(deltaIterations)

        XCTAssertLessThan(
            avgDelta * 10,
            avgResync,
            "expected single-row applyDelta (\(avgDelta)s) to be at least 10x faster than 1000-row resync (\(avgResync)s)"
        )
        let after = try store.read()
        XCTAssertEqual(after.rev, baseRev + deltaIterations)
        XCTAssertEqual(after.bank.answers.count, 1000)
        XCTAssertEqual(after.bank.answers["question_0500"]?.value, ["updated answer value 500 (\(deltaIterations - 1))"])
    }
}
