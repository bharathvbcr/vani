import Foundation
import XCTest
@testable import VaniApply
import VaniApplyKit

@MainActor
final class SheetErrorsAndDraftStatusTests: XCTestCase {
    private func folder() throws -> URL {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("vani-sheet-errors-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    private func makeModel(store: BankStore, readBank: (@Sendable (BankStore) throws -> Snapshot)? = nil) -> AppModel {
        if let readBank {
            return AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false, readBank: readBank)
        }
        return AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false)
    }

    func testSheetMutationsReturnErrorWithoutSettingActionErrorWhenReportErrorIsFalse() async throws {
        let store = BankStore(directory: try folder())
        let m = makeModel(store: store)
        XCTAssertNil(m.actionError)

        // add: secret-classified question fails validation
        let addResult = await m.add(question: "Password", kind: .text, text: "hunter2", reportError: false)
        if case let .failure(err) = addResult {
            XCTAssertFalse(err.description.isEmpty)
        } else {
            XCTFail("expected add to fail for a secret question")
        }
        XCTAssertNil(m.actionError, "reportError: false must not set model.actionError")

        // edit: missing key fails
        let editResult = await m.edit(key: "does not exist", text: "updated", reportError: false)
        if case let .failure(err) = editResult {
            XCTAssertTrue(err.description.contains("deleted elsewhere"))
        } else {
            XCTFail("expected edit to fail for a missing key")
        }
        XCTAssertNil(m.actionError, "reportError: false must not set model.actionError")

        // addWording: missing key fails
        let wordingResult = await m.addWording("Another wording", to: "does not exist", reportError: false)
        if case let .failure(err) = wordingResult {
            XCTAssertFalse(err.description.isEmpty)
        } else {
            XCTFail("expected addWording to fail for a missing key")
        }
        XCTAssertNil(m.actionError, "reportError: false must not set model.actionError")

        // saveDraft: secret-classified question fails
        let draftResult = await m.saveDraft(question: "Password", text: "draft text", reportError: false)
        if case let .failure(err) = draftResult {
            XCTAssertFalse(err.description.isEmpty)
        } else {
            XCTFail("expected saveDraft to fail for a secret question")
        }
        XCTAssertNil(m.actionError, "reportError: false must not set model.actionError")
    }

    func testSheetMutationsReturnStoreErrorWithoutSettingActionErrorWhenStoreIsInError() async throws {
        let store = BankStore(directory: try folder())
        let m = makeModel(store: store, readBank: { _ in throw BankError("corrupt bank") })
        XCTAssertNotNil(m.storeError)
        XCTAssertNil(m.actionError)

        let result = await m.saveDraft(question: "Why us?", text: "Because of the mission.", reportError: false)
        if case let .failure(err) = result {
            XCTAssertTrue(err.description.contains("corrupt bank"))
        } else {
            XCTFail("expected saveDraft to fail when storeError is set")
        }
        XCTAssertNil(m.actionError, "reportError: false must not set model.actionError when store is in error")
    }

    func testDefaultReportErrorStillPopulatesActionError() async throws {
        let store = BankStore(directory: try folder())
        let m = makeModel(store: store)
        XCTAssertNil(m.actionError)

        let result = await m.edit(key: "missing", text: "value")
        if case .failure = result {
            XCTAssertNotNil(m.actionError, "default reportError: true must still set model.actionError")
        } else {
            XCTFail("expected edit to fail for a missing key")
        }
    }

    func testDraftStatusClassifiesSuccessReplies() {
        let reply = DraftReply(draft: "I am excited to join.", model: "claude-sonnet-4", evidence_items: 4)
        XCTAssertEqual(
            DraftStatus.classify(reply),
            .success("Drafted with claude-sonnet-4 from 4 knowledge-base entries.")
        )

        let defaultsReply = DraftReply(draft: "Fallback defaults.")
        XCTAssertEqual(
            DraftStatus.classify(defaultsReply),
            .success("Drafted with Claude from 0 knowledge-base entries.")
        )
    }

    func testDraftStatusClassifiesErrorReplies() {
        let budget = DraftStatus.classify(DraftReply(error: "over cap", code: "budget_exhausted"))
        if case let .error(msg) = budget {
            XCTAssertTrue(msg.contains("budget is spent"))
        } else {
            XCTFail("expected .error for budget_exhausted, got \(budget)")
        }

        let account = DraftStatus.classify(DraftReply(error: "missing key", code: "account"))
        if case let .error(msg) = account {
            XCTAssertTrue(msg.contains("anthropic-account"))
            XCTAssertTrue(msg.contains("missing key"))
        } else {
            XCTFail("expected .error for account, got \(account)")
        }

        let config = DraftStatus.classify(DraftReply(error: "no llm", code: "config"))
        if case let .error(msg) = config {
            XCTAssertTrue(msg.contains("Settings ▸ Claude drafting"))
            XCTAssertTrue(msg.contains("no llm"))
        } else {
            XCTFail("expected .error for config, got \(config)")
        }

        let timeout = DraftStatus.classify(DraftReply(error: "timed out", code: "timeout"))
        if case let .error(msg) = timeout {
            XCTAssertTrue(msg.contains("in time"))
        } else {
            XCTFail("expected .error for timeout, got \(timeout)")
        }

        let ungroundedReply = DraftReply(error: "ungrounded", code: "ungrounded", kind: "figure")
        let ungrounded = DraftStatus.classify(ungroundedReply)
        XCTAssertEqual(ungrounded, .error(ungroundedReply.ungroundedText ?? ""))

        let generic = DraftStatus.classify(DraftReply(error: "unexpected failure"))
        XCTAssertEqual(generic, .error("unexpected failure"))

        let empty = DraftStatus.classify(DraftReply())
        XCTAssertEqual(empty, .error("Drafting failed."))
    }
}
