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

    // MARK: - Multi-window isolation & active-window routing

    func testMultiWindowConfirmationIsolation() async {
        let coordinator = FeedbackCoordinator()
        let mainID = FeedbackCoordinator.mainWindowID
        let studioA = FeedbackCoordinator.studioWindowID(for: "job:alpha")
        let studioB = FeedbackCoordinator.studioWindowID(for: "job:beta")

        coordinator.registerWindow(mainID)
        coordinator.registerWindow(studioA)
        coordinator.registerWindow(studioB)

        var studioAConfirmed = false
        coordinator.confirm(
            title: "Discard draft?",
            message: "Removes unsaved edits in Studio A.",
            confirmLabel: "Discard",
            in: studioA
        ) {
            studioAConfirmed = true
        }

        XCTAssertNotNil(coordinator.host(for: studioA).pendingConfirmation)
        XCTAssertNil(coordinator.host(for: mainID).pendingConfirmation, "Studio A confirmation must not appear in main window")
        XCTAssertNil(coordinator.host(for: studioB).pendingConfirmation, "Studio A confirmation must not appear in Studio B")

        await coordinator.confirmPending(in: studioA)
        XCTAssertTrue(studioAConfirmed)
        XCTAssertNil(coordinator.host(for: studioA).pendingConfirmation)
    }

    func testMultiWindowUndoToastIsolation() async {
        let coordinator = FeedbackCoordinator(undoTimeout: .seconds(10))
        let mainID = FeedbackCoordinator.mainWindowID
        let studioA = FeedbackCoordinator.studioWindowID(for: "job:alpha")
        let studioB = FeedbackCoordinator.studioWindowID(for: "job:beta")

        coordinator.registerWindow(mainID)
        coordinator.registerWindow(studioA)
        coordinator.registerWindow(studioB)

        var undone = false
        coordinator.showUndo(message: "Reverted bullet edit.", in: studioA) {
            undone = true
        }

        XCTAssertEqual(coordinator.host(for: studioA).currentToast?.message, "Reverted bullet edit.")
        XCTAssertNil(coordinator.host(for: mainID).currentToast, "Studio A toast must not appear in main window")
        XCTAssertNil(coordinator.host(for: studioB).currentToast, "Studio A toast must not appear in Studio B")

        await coordinator.performUndo(in: studioA)
        XCTAssertTrue(undone)
        XCTAssertNil(coordinator.host(for: studioA).currentToast)
    }

    func testActiveWindowErrorRoutingAndFallback() {
        let coordinator = FeedbackCoordinator()
        let mainID = FeedbackCoordinator.mainWindowID
        let studioA = FeedbackCoordinator.studioWindowID(for: "job:alpha")
        let studioB = FeedbackCoordinator.studioWindowID(for: "job:beta")

        coordinator.registerWindow(mainID)
        coordinator.registerWindow(studioA)
        coordinator.registerWindow(studioB)

        var mainError: String?
        var studioAError: String?
        _ = coordinator.pushErrorScope(in: mainID) { mainError = $0 }
        let studioAScope = coordinator.pushErrorScope(in: studioA) { studioAError = $0 }

        // Active window is studioB (most recently registered), which has no sheet scope.
        XCTAssertEqual(coordinator.activeWindowID, studioB)
        XCTAssertFalse(coordinator.hasActiveErrorScope)
        XCTAssertFalse(coordinator.reportError("No scope in Studio B"), "Errors must not leak into background window sheets")
        XCTAssertNil(mainError)
        XCTAssertNil(studioAError)

        // Focusing studioA routes errors to studioA's sheet scope only.
        coordinator.setActiveWindow(studioA)
        XCTAssertTrue(coordinator.hasActiveErrorScope)
        XCTAssertTrue(coordinator.reportError("Failed in Studio A"))
        XCTAssertEqual(studioAError, "Failed in Studio A")
        XCTAssertNil(mainError)

        // Popping studioA's sheet scope causes fallback to false even while main still has a scope.
        coordinator.popErrorScope(studioAScope, in: studioA)
        XCTAssertFalse(coordinator.hasActiveErrorScope)
        XCTAssertFalse(coordinator.reportError("After Studio A sheet closed"))
        XCTAssertNil(mainError)

        // Unregistering studioA falls back activeWindowID to the previous registered window (studioB),
        // then focusing main routes to main's sheet scope.
        coordinator.unregisterWindow(studioA)
        XCTAssertEqual(coordinator.activeWindowID, studioB)
        coordinator.setActiveWindow(mainID)
        XCTAssertTrue(coordinator.reportError("Failed in Main"))
        XCTAssertEqual(mainError, "Failed in Main")
    }

    func testAppModelRoutesErrorsToFocusedStudioWindowBeforeMainActionError() async throws {
        let dir = try tempFolder()
        let store = BankStore(directory: dir)
        let model = AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false)
        let coordinator = FeedbackCoordinator()
        model.feedback = coordinator

        let studioID = FeedbackCoordinator.studioWindowID(for: "job:studio")
        coordinator.registerWindow(FeedbackCoordinator.mainWindowID)
        coordinator.registerWindow(studioID)
        coordinator.setActiveWindow(studioID)

        var mainError: String?
        var studioError: String?
        _ = coordinator.pushErrorScope(in: FeedbackCoordinator.mainWindowID) { mainError = $0 }
        let studioScope = coordinator.pushErrorScope(in: studioID) { studioError = $0 }

        let okInStudio = await model.edit(key: "missing-in-studio", text: "value")
        XCTAssertFalse(okInStudio)
        XCTAssertNotNil(studioError)
        XCTAssertNil(mainError)
        XCTAssertNil(model.actionError)

        // Once the studio sheet closes, errors fall back to model.actionError while studio remains active.
        coordinator.popErrorScope(studioScope, in: studioID)
        studioError = nil
        let okAfterStudioSheetClosed = await model.edit(key: "missing-in-studio", text: "value")
        XCTAssertFalse(okAfterStudioSheetClosed)
        XCTAssertNil(studioError)
        XCTAssertNil(mainError)
        XCTAssertNotNil(model.actionError)
    }
}
