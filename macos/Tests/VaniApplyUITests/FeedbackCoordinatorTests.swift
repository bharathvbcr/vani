import Foundation
import XCTest
@testable import VaniApply
import VaniApplyKit

@MainActor
final class FeedbackCoordinatorTests: XCTestCase {
    private func tempFolder() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("vani-feedback-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        return dir
    }

    // MARK: - Destructive confirmations

    func testConfirmExecutesActionOnceAndClearsPending() async {
        let coordinator = FeedbackCoordinator()
        var executions = 0

        let request = DestructiveActionRequest(
            title: "Remove Key?",
            message: "Deletes the key from Keychain.",
            confirmLabel: "Remove Key"
        ) {
            executions += 1
        }
        coordinator.confirm(request)
        XCTAssertEqual(coordinator.pendingConfirmation?.id, request.id)
        XCTAssertEqual(coordinator.pendingConfirmation?.title, "Remove Key?")
        XCTAssertEqual(coordinator.pendingConfirmation?.confirmLabel, "Remove Key")

        await coordinator.confirmPending()
        XCTAssertNil(coordinator.pendingConfirmation)
        XCTAssertEqual(executions, 1)

        // Re-invoking with the same request does not run twice.
        let duplicateTask = coordinator.performConfirmed(request)
        XCTAssertNil(duplicateTask)
        XCTAssertEqual(executions, 1)
    }

    func testCancelPendingAbortsActionAndClearsState() {
        let coordinator = FeedbackCoordinator()
        var ran = false

        coordinator.confirm(
            title: "Clear reading?",
            message: "Removes Sonnet reading.",
            confirmLabel: "Clear Reading"
        ) {
            ran = true
        }
        XCTAssertNotNil(coordinator.pendingConfirmation)

        coordinator.cancelPending()
        XCTAssertNil(coordinator.pendingConfirmation)
        XCTAssertFalse(ran)
    }

    func testPerformConfirmedRunsEvenIfDismissalClearedPendingFirst() async {
        let coordinator = FeedbackCoordinator()
        var ran = 0
        let request = DestructiveActionRequest(
            title: "Exclude Acme?",
            message: "Hides roles.",
            confirmLabel: "Exclude Company"
        ) {
            ran += 1
        }
        coordinator.confirm(request)
        // Simulate SwiftUI clearing isPresented before the destructive button closure fires.
        coordinator.cancelPending()
        let task = coordinator.performConfirmed(request)
        await task?.value
        XCTAssertEqual(ran, 1)
    }

    // MARK: - Undo toast queue, expiration, and reversal

    func testUndoToastReversesMutationAndCancelsTimer() async throws {
        let coordinator = FeedbackCoordinator(undoTimeout: .milliseconds(120))
        var hosts = ["jobs.lever.co"]
        let removed = hosts.removeFirst()

        coordinator.showUndo(message: "Removed “\(removed)” from disabled sites.") {
            hosts.append(removed)
        }
        XCTAssertEqual(coordinator.currentToast?.message, "Removed “jobs.lever.co” from disabled sites.")
        XCTAssertEqual(hosts, [])

        await coordinator.performUndo()
        XCTAssertNil(coordinator.currentToast)
        XCTAssertEqual(hosts, ["jobs.lever.co"])

        // Wait past the original timeout to ensure the cancelled timer does not interfere.
        try await Task.sleep(for: .milliseconds(180))
        XCTAssertNil(coordinator.currentToast)
        XCTAssertEqual(hosts, ["jobs.lever.co"])
    }

    func testUndoToastExpiresAfterTimeout() async throws {
        let coordinator = FeedbackCoordinator(undoTimeout: .milliseconds(60))
        var undone = false

        coordinator.showUndo(message: "Excluded “Acme”.") {
            undone = true
        }
        XCTAssertNotNil(coordinator.currentToast)

        try await Task.sleep(for: .milliseconds(150))
        XCTAssertNil(coordinator.currentToast)
        XCTAssertFalse(undone)
    }

    func testUndoToastQueueAdvancesOnDismissAndUndo() async throws {
        let coordinator = FeedbackCoordinator(undoTimeout: .seconds(10))
        var restored: [String] = []

        coordinator.showUndo(message: "First") { restored.append("First") }
        coordinator.showUndo(message: "Second") { restored.append("Second") }

        XCTAssertEqual(coordinator.currentToast?.message, "First")
        XCTAssertEqual(coordinator.pendingToasts.count, 1)

        // Dismiss first without undoing; second becomes active.
        coordinator.dismissToast()
        XCTAssertEqual(coordinator.currentToast?.message, "Second")
        XCTAssertTrue(coordinator.pendingToasts.isEmpty)
        XCTAssertEqual(restored, [])

        // Undo second; queue becomes empty.
        await coordinator.performUndo()
        XCTAssertNil(coordinator.currentToast)
        XCTAssertEqual(restored, ["Second"])
    }

    // MARK: - SheetErrorScope push/pop routing

    func testSheetErrorScopeRoutesToTopmostAndFallsBackAfterPop() {
        let coordinator = FeedbackCoordinator()
        var outerError: String?
        var innerError: String?

        XCTAssertFalse(coordinator.hasActiveErrorScope)
        XCTAssertFalse(coordinator.reportError("Main window error"))

        let outerID = coordinator.pushErrorScope { outerError = $0 }
        XCTAssertTrue(coordinator.hasActiveErrorScope)
        XCTAssertTrue(coordinator.reportError("Outer error"))
        XCTAssertEqual(outerError, "Outer error")

        let innerID = coordinator.pushErrorScope { innerError = $0 }
        XCTAssertTrue(coordinator.reportError("Inner error"))
        XCTAssertEqual(innerError, "Inner error")
        XCTAssertEqual(outerError, "Outer error")

        coordinator.popErrorScope(innerID)
        XCTAssertTrue(coordinator.reportError("Back to outer"))
        XCTAssertEqual(outerError, "Back to outer")

        coordinator.popErrorScope(outerID)
        XCTAssertFalse(coordinator.hasActiveErrorScope)
        XCTAssertFalse(coordinator.reportError("Main window again"))
    }

    func testSheetErrorScopeOutOfOrderPopRemovesMatchingScopeOnly() {
        let coordinator = FeedbackCoordinator()
        var first: String?
        var second: String?

        let firstID = coordinator.pushErrorScope { first = $0 }
        let secondID = coordinator.pushErrorScope { second = $0 }

        // Pop the outer scope first; inner remains active.
        coordinator.popErrorScope(firstID)
        XCTAssertTrue(coordinator.reportError("Still inner"))
        XCTAssertEqual(second, "Still inner")
        XCTAssertNil(first)

        coordinator.popErrorScope(secondID)
        XCTAssertFalse(coordinator.hasActiveErrorScope)
        XCTAssertFalse(coordinator.reportError("Fallback"))
    }

    func testAppModelChangeRoutesErrorsToActiveSheetScopeAndFallsBackToActionError() async throws {
        let dir = try tempFolder()
        let store = BankStore(directory: dir)
        let model = AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false)
        let coordinator = FeedbackCoordinator()
        model.feedback = coordinator

        var sheetError: String?
        let scopeID = coordinator.pushErrorScope { sheetError = $0 }

        // Editing a nonexistent answer fails inside AppModel.change(...).
        let okWhileOpen = await model.edit(key: "does not exist", text: "value")
        XCTAssertFalse(okWhileOpen)
        XCTAssertNotNil(sheetError)
        XCTAssertNil(model.actionError, "Active SheetErrorScope must suppress ContentView.alert")

        // Popping the scope restores main-window alert fallback.
        coordinator.popErrorScope(scopeID)
        sheetError = nil
        let okAfterClose = await model.edit(key: "does not exist", text: "value")
        XCTAssertFalse(okAfterClose)
        XCTAssertNil(sheetError)
        XCTAssertNotNil(model.actionError, "Main-window errors must fall back to model.actionError after sheet closes")
    }

    // MARK: - Alert & notice queue

    func testSimultaneousErrorAndNoticeQueueWithoutDroppingEither() {
        let coordinator = FeedbackCoordinator()
        var dismissedError = false
        var dismissedNotice = false

        coordinator.presentError(
            UserFacingError(message: "Could not save changes.", canRetry: true),
            onDismiss: { dismissedError = true }
        )
        coordinator.presentNotice(
            "Chrome can now reach Vani Apply.",
            onDismiss: { dismissedNotice = true }
        )

        XCTAssertEqual(coordinator.currentAlert?.message, "Could not save changes.")
        XCTAssertEqual(coordinator.pendingAlerts.count, 1)
        XCTAssertEqual(coordinator.pendingAlerts.first?.message, "Chrome can now reach Vani Apply.")

        // Dismissing the error advances cleanly to the queued notice.
        coordinator.dismissAlert()
        XCTAssertTrue(dismissedError)
        XCTAssertFalse(dismissedNotice)
        XCTAssertEqual(coordinator.currentAlert?.message, "Chrome can now reach Vani Apply.")
        XCTAssertTrue(coordinator.pendingAlerts.isEmpty)

        // Dismissing the notice empties the queue.
        coordinator.dismissAlert()
        XCTAssertTrue(dismissedNotice)
        XCTAssertNil(coordinator.currentAlert)
    }

    func testAlertRetryRunsOncePerClickAndAdvancesQueue() async {
        let coordinator = FeedbackCoordinator()
        var retryCount = 0

        coordinator.presentError(
            UserFacingError(message: "Failed to save mark.", canRetry: true),
            title: "Jobs",
            onRetry: { retryCount += 1 }
        )
        coordinator.presentNotice("Queued notice.")

        guard let item = coordinator.currentAlert else {
            return XCTFail("Expected currentAlert to be set")
        }

        let firstTask = coordinator.retryAlert(item)
        XCTAssertNotNil(firstTask)
        // A duplicate click on the same alert item must not invoke onRetry a second time.
        let duplicateTask = coordinator.retryAlert(item)
        XCTAssertNil(duplicateTask)

        await firstTask?.value
        XCTAssertEqual(retryCount, 1)
        XCTAssertEqual(coordinator.currentAlert?.message, "Queued notice.")

        // Simulating SwiftUI's isPresented = false write for the already-dismissed first alert
        // must not dismiss the newly promoted queued notice.
        coordinator.dismissAlert(id: item.id)
        XCTAssertEqual(coordinator.currentAlert?.message, "Queued notice.")
    }

    // MARK: - Alert queue bounds

    func testIdenticalAlertIsNotQueuedWhileOneIsShowingOrPending() {
        let coordinator = FeedbackCoordinator()
        for _ in 0..<5 {
            coordinator.presentError(UserFacingError(message: "Draft settings are not valid settings JSON."))
        }
        XCTAssertEqual(coordinator.currentAlert?.message, "Draft settings are not valid settings JSON.")
        XCTAssertTrue(coordinator.pendingAlerts.isEmpty, "an identical alert already showing must not queue again")

        coordinator.presentNotice("Chrome can now reach Vani Apply.")
        coordinator.presentNotice("Chrome can now reach Vani Apply.")
        XCTAssertEqual(coordinator.pendingAlerts.map(\.message), ["Chrome can now reach Vani Apply."],
                       "an identical alert already pending must not queue again")

        // Same message under another title is a different alert.
        coordinator.presentNotice("Chrome can now reach Vani Apply.", title: "Browsers")
        XCTAssertEqual(coordinator.pendingAlerts.count, 2)

        // Once the shown one is dismissed, the same message may be raised again.
        coordinator.dismissAlert()
        coordinator.dismissAlert()
        coordinator.dismissAlert()
        XCTAssertNil(coordinator.currentAlert)
        coordinator.presentError(UserFacingError(message: "Draft settings are not valid settings JSON."))
        XCTAssertEqual(coordinator.currentAlert?.message, "Draft settings are not valid settings JSON.")
    }

    func testPendingAlertQueueIsBoundedAndDropsTheOldestWaitingAlert() {
        let coordinator = FeedbackCoordinator()
        var dropped: [String] = []
        coordinator.presentNotice("shown")
        for i in 0..<20 {
            let message = "error \(i)"
            coordinator.presentError(UserFacingError(message: message), onDismiss: { dropped.append(message) })
        }
        XCTAssertEqual(coordinator.currentAlert?.message, "shown", "the alert on screen is never dropped")
        XCTAssertEqual(coordinator.pendingAlerts.count, 8)
        XCTAssertEqual(coordinator.pendingAlerts.map(\.message), (12..<20).map { "error \($0)" },
                       "the newest alerts are kept, the oldest waiting ones dropped")
        XCTAssertEqual(dropped, (0..<12).map { "error \($0)" },
                       "a dropped alert's onDismiss runs so its owner can clear its state")
    }

    func testAppModelReloadWithBadDraftSettingsRaisesOneAlertNotOnePerReload() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("vani-feedback-dedupe-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        try Data("{bad".utf8).write(to: dir.appendingPathComponent("draft-settings.json"))
        let model = AppModel(store: BankStore(directory: dir), autoRegisterAgent: false, autoStartTimer: false)
        XCTAssertNotNil(model.draftSettingsProblem)
        let coordinator = FeedbackCoordinator()
        model.feedback = coordinator
        for _ in 0..<10 { await model.reload() }
        model.actionError = model.actionError // an unchanged assignment raises nothing
        let raised = (coordinator.currentAlert.map { [$0] } ?? []) + coordinator.pendingAlerts
        XCTAssertEqual(raised.count, 1, "reload() re-sets the same draft settings problem; it must not stack alerts: \(raised.map(\.message))")
    }
}
