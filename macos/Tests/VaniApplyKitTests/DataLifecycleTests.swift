import Foundation
import XCTest
@testable import VaniApplyKit

/// The destructive and export operations of the data lifecycle: clear, delete, export.
final class DataLifecycleTests: XCTestCase {
    func testClearBankKeepsSettingsBumpsTheRevisionAndDropsTheBackup() throws {
        let store = BankStore(directory: try tempDir(self))
        let settings: [String: Any] = ["captureSelfId": false, "disabledHosts": ["blocked.example"]]
        _ = try store.put(baseRev: 0, bank: bankJSON([answerJSON("aa"), answerJSON("bb")], settings: settings))
        try Data("{}".utf8).write(to: store.directory.appendingPathComponent("bank.pre-import.json"))
        let before = try store.read()

        let snap = try store.clearBank()
        XCTAssertEqual(snap.rev, before.rev + 1)
        XCTAssertTrue(snap.bank.answers.isEmpty)
        XCTAssertEqual(snap.bank.settings, before.bank.settings)
        XCTAssertEqual(try store.read().bank.answers.count, 0)
        XCTAssertFalse(store.hasPreImportBackup())
    }

    func testClearActivityRemovesTheLogAndItsRotation() throws {
        let store = BankStore(directory: try tempDir(self))
        try store.log(ActivityEntry(source: .app, event: .edit))
        try Data("old\n".utf8).write(to: store.directory.appendingPathComponent("activity.1.jsonl"))
        try store.clearActivity()
        let fm = FileManager.default
        XCTAssertFalse(fm.fileExists(atPath: store.directory.appendingPathComponent("activity.jsonl").path))
        XCTAssertFalse(fm.fileExists(atPath: store.directory.appendingPathComponent("activity.1.jsonl").path))
        XCTAssertNoThrow(try store.clearActivity(), "clearing a log that is already gone is not an error")
    }

    func testExportActivityIsRotatedThenCurrentAndFailsOnAnUnreadableLog() throws {
        let store = BankStore(directory: try tempDir(self))
        try Data("rotated\n".utf8).write(to: store.directory.appendingPathComponent("activity.1.jsonl"))
        try Data("current\n".utf8).write(to: store.directory.appendingPathComponent("activity.jsonl"))
        XCTAssertEqual(String(decoding: try store.exportActivityData(), as: UTF8.self), "rotated\ncurrent\n")

        // A log that exists but cannot be read used to be skipped, so the export looked whole and was not.
        let broken = BankStore(directory: try tempDir(self))
        try FileManager.default.createDirectory(at: broken.directory.appendingPathComponent("activity.jsonl"), withIntermediateDirectories: true)
        XCTAssertThrowsError(try broken.exportActivityData())
        XCTAssertEqual(try BankStore(directory: try tempDir(self)).exportActivityData(), Data())
    }

    func testCoverDeleteRemovesOnlyThatJobsLetter() throws {
        let letters = CoverStore(directory: try tempDir(self).appendingPathComponent("letters", isDirectory: true))
        let pdf = Data("%PDF-1.4\ncover\n".utf8)
        let first = try letters.put(key: "https://a.example/1", name: "Cover_Letter.pdf", pdf: pdf, body: "Body for the first job.")
        _ = try letters.put(key: "https://a.example/2", name: "Cover_Letter.pdf", pdf: Data("%PDF-1.4\nother\n".utf8), body: "Body for the second job.")

        XCTAssertEqual(try letters.delete(key: "https://a.example/1"), true)
        XCTAssertNil(try letters.get(key: "https://a.example/1"))
        XCTAssertEqual(try letters.get(key: "https://a.example/2")?.body, "Body for the second job.")
        XCTAssertFalse(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(first.file).path))
        XCTAssertEqual(try letters.delete(key: "https://a.example/1"), false)
    }

    /// Mark `url` user-immutable (Finder's "Locked"), so removing it fails; undone when the test ends.
    private func lock(_ url: URL) throws {
        try FileManager.default.setAttributes([.immutable: true], ofItemAtPath: url.path)
        addTeardownBlock { try? FileManager.default.setAttributes([.immutable: false], ofItemAtPath: url.path) }
    }

    private func unlock(_ url: URL) throws {
        try FileManager.default.setAttributes([.immutable: false], ofItemAtPath: url.path)
    }

    func testClearBankReportsAPreImportBackupItCouldNotRemove() throws {
        let store = BankStore(directory: try tempDir(self))
        _ = try store.put(baseRev: 0, bank: bankJSON([answerJSON("aa")]))
        try Data("{}".utf8).write(to: store.preImportBackupURL)
        try lock(store.preImportBackupURL)

        XCTAssertThrowsError(try store.clearBank()) { error in
            guard let kept = error as? BankStore.BackupNotRemoved else { return XCTFail("\(error)") }
            XCTAssertTrue(kept.snapshot.bank.answers.isEmpty, "the answers were still cleared")
            XCTAssertTrue(kept.description.contains("still holds the earlier answers"))
        }
        XCTAssertTrue(store.hasPreImportBackup(), "the backup is still on disk and must still be tracked")
        XCTAssertEqual(try store.read().bank.answers.count, 0)

        try unlock(store.preImportBackupURL)
        XCTAssertNoThrow(try store.clearBank())
        XCTAssertFalse(store.hasPreImportBackup())
    }

    func testRestoreReportsAPreImportBackupItCouldNotRemove() throws {
        let store = BankStore(directory: try tempDir(self))
        _ = try store.put(baseRev: 0, bank: bankJSON([answerJSON("aa")]))
        _ = try store.replaceWithBackup(bank: Bank.empty)
        try lock(store.preImportBackupURL)

        XCTAssertThrowsError(try store.restorePreImportBackup()) { error in
            guard let kept = error as? BankStore.BackupNotRemoved else { return XCTFail("\(error)") }
            XCTAssertEqual(kept.snapshot.bank.answers.count, 1, "the bank was still restored")
        }
        XCTAssertEqual(try store.read().bank.answers.count, 1)
        XCTAssertTrue(store.hasPreImportBackup())
    }

    func testClearActivityReturnsTheClearedStampAndALaterAppendChangesIt() throws {
        let store = BankStore(directory: try tempDir(self))
        try store.log(ActivityEntry(source: .app, event: .edit))
        let cleared = try store.clearActivity()
        XCTAssertEqual(cleared, store.activityStamp(), "the stamp is the empty log's")
        // An append after the lock is released (a native host's log) must not match the cleared stamp,
        // or the app would treat the new entry as already loaded.
        try store.log(ActivityEntry(source: .chrome, event: .fill))
        XCTAssertNotEqual(cleared, store.activityStamp())
    }

    func testCoverDeleteKeepsTheEntryWhenAFileCannotBeRemovedAndRetries() throws {
        let letters = CoverStore(directory: try tempDir(self).appendingPathComponent("letters", isDirectory: true))
        let entry = try letters.put(key: "https://a.example/1", name: "Cover_Letter.pdf", pdf: Data("%PDF-1.4\ncover\n".utf8), body: "Body for the first job.")
        let text = letters.directory.appendingPathComponent(entry.textFile)
        try lock(text)

        XCTAssertThrowsError(try letters.delete(key: "https://a.example/1"))
        XCTAssertNotNil(try letters.info(key: "https://a.example/1"), "the entry stays so a retry can remove the file")
        XCTAssertTrue(FileManager.default.fileExists(atPath: text.path))

        try unlock(text)
        XCTAssertEqual(try letters.delete(key: "https://a.example/1"), true)
        XCTAssertFalse(FileManager.default.fileExists(atPath: text.path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: letters.directory.appendingPathComponent(entry.file).path))
        XCTAssertNil(try letters.info(key: "https://a.example/1"))
    }

    func testResumeDeleteKeepsTheEntryWhenTheFileCannotBeRemovedAndRetries() throws {
        let resumes = ResumeStore(directory: try tempDir(self).appendingPathComponent("resumes", isDirectory: true))
        let entry = try resumes.put(key: "https://a.example/1", name: "Resume.pdf", data: Data("%PDF-1.4\nresume\n".utf8))
        let file = resumes.directory.appendingPathComponent(entry.file)
        try lock(file)

        XCTAssertThrowsError(try resumes.delete(key: "https://a.example/1"))
        XCTAssertNotNil(try resumes.info(key: "https://a.example/1"))

        try unlock(file)
        XCTAssertEqual(try resumes.delete(key: "https://a.example/1"), true)
        XCTAssertFalse(FileManager.default.fileExists(atPath: file.path))
    }

    func testRunDataCommandChecksTheExitStatus() throws {
        func run(_ body: String) throws -> (ok: Bool, message: String) {
            DraftRunner(vaniBinary: try fakeVani(self, body: body)).runDataCommand(["wipe", "--scope", "keychain", "--yes", "--json"])
        }
        // Exit 1 with a report and no error text: a partial wipe. It used to count as success.
        XCTAssertFalse(try run("#!/bin/sh\necho '{\"scope\":\"keychain\"}'\nexit 1\n").ok)
        // Exit 1 with nothing at all.
        XCTAssertFalse(try run("#!/bin/sh\nexit 1\n").ok)
        // Exit 0 with an error object.
        XCTAssertFalse(try run("#!/bin/sh\necho '{\"error\":\"nope\"}'\nexit 0\n").ok)
        // Exit 0 with a report.
        XCTAssertTrue(try run("#!/bin/sh\necho '{\"scope\":\"keychain\"}'\nexit 0\n").ok)
    }

    func testContactNeverStoredIsOnlyAnAnswerThatTheContactIsAbsent() {
        XCTAssertTrue(Bank.contactNeverStored(["status": "missing"]))
        XCTAssertTrue(Bank.contactNeverStored(["error": "key email is not stored"]))
        for bad: [String: Any] in [[:], ["status": "not_run"], ["code": "unavailable"], ["code": "unsupported"],
                                   ["error": "jarvis exploded"], ["status": "something-new"]] {
            XCTAssertFalse(Bank.contactNeverStored(bad), "\(bad)")
        }
    }

    func testMergingContactsAddsValuesAndKeepsTheRest() {
        var bank = Bank.empty
        bank.answers["city"] = answer("city", "Berlin")
        let merged = bank.mergingContacts(["email": "jane@example.invalid", "phone": ""], now: "2026-12-14T00:00:00.000Z")
        XCTAssertEqual(merged.answers["email"]?.value, ["jane@example.invalid"])
        XCTAssertNil(merged.answers["phone"])
        XCTAssertEqual(merged.answers["city"]?.value, ["Berlin"])
    }
}
