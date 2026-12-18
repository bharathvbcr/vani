import AppKit
import Foundation
import SwiftUI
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
        // Isolated from the machine's live VoiceOver setting, which would pause expiration.
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(60),
            announcer: AccessibilityAnnouncer { _, _ in },
            isVoiceOverEnabled: { false },
            observesVoiceOverChanges: false
        )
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

    func testUndoToastPostsAnnouncementOnPresentAndQueueAdvance() async {
        var announcements: [String] = []
        let coordinator = FeedbackCoordinator(
            undoTimeout: .seconds(10),
            announcer: AccessibilityAnnouncer { message, _ in
                announcements.append(message)
            },
            isVoiceOverEnabled: { false }
        )

        coordinator.showUndo(message: "Excluded “Acme”.") {}
        coordinator.showUndo(message: "Removed “jobs.lever.co” from disabled sites.") {}

        XCTAssertEqual(announcements.count, 1)
        XCTAssertEqual(announcements.first, "Excluded “Acme”. Undo available (Command Z).")

        coordinator.dismissToast()
        XCTAssertEqual(announcements.count, 2)
        XCTAssertEqual(announcements.last, "Removed “jobs.lever.co” from disabled sites. Undo available (Command Z).")

        await coordinator.performUndo()
        XCTAssertEqual(announcements.count, 2)
    }

    func testUndoToastTimerPausesOnHoverAndFocusAndResumesRemainingDuration() async throws {
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(160),
            announcer: AccessibilityAnnouncer { _, _ in },
            isVoiceOverEnabled: { false }
        )

        coordinator.showUndo(message: "Excluded “Acme”.") {}
        XCTAssertNotNil(coordinator.currentToast)
        XCTAssertFalse(coordinator.isToastTimerPaused)

        try await Task.sleep(for: .milliseconds(60))
        coordinator.setToastHovered(true)
        XCTAssertTrue(coordinator.isToastTimerPaused)

        // Wait well past the original 160 ms timeout while hovered; toast must remain visible.
        try await Task.sleep(for: .milliseconds(240))
        XCTAssertNotNil(coordinator.currentToast)

        // Focus takes over before hover leaves; timer must stay paused.
        coordinator.setToastFocused(true)
        coordinator.setToastHovered(false)
        XCTAssertTrue(coordinator.isToastTimerPaused)
        try await Task.sleep(for: .milliseconds(180))
        XCTAssertNotNil(coordinator.currentToast)

        // Once both hover and focus end, the remaining duration resumes and expires cleanly.
        coordinator.setToastFocused(false)
        XCTAssertFalse(coordinator.isToastTimerPaused)
        try await Task.sleep(for: .milliseconds(240))
        XCTAssertNil(coordinator.currentToast)
    }

    func testUndoToastKeepOpenDisablesAutoDismissForCurrentToastOnly() async throws {
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(80),
            announcer: AccessibilityAnnouncer { _, _ in },
            isVoiceOverEnabled: { false }
        )

        coordinator.showUndo(message: "First") {}
        coordinator.showUndo(message: "Second") {}

        coordinator.keepCurrentToastOpen()
        XCTAssertTrue(coordinator.isToastKeptOpen)
        XCTAssertTrue(coordinator.isToastTimerPaused)

        try await Task.sleep(for: .milliseconds(200))
        XCTAssertEqual(coordinator.currentToast?.message, "First")

        // Hovering and unhovering must not re-arm expiration while kept open.
        coordinator.setToastHovered(true)
        coordinator.setToastHovered(false)
        try await Task.sleep(for: .milliseconds(150))
        XCTAssertEqual(coordinator.currentToast?.message, "First")

        // Dismissing advances to the next queued toast with a fresh timer and reset Keep Open state.
        coordinator.dismissToast()
        XCTAssertEqual(coordinator.currentToast?.message, "Second")
        XCTAssertFalse(coordinator.isToastKeptOpen)
        try await Task.sleep(for: .milliseconds(200))
        XCTAssertNil(coordinator.currentToast)
    }

    /// The banner keeps its view identity when the next queued toast replaces the current one, so no
    /// new hover event arrives while the pointer stays on it: the hover the view reported still holds.
    func testUndoToastUnderPointerDoesNotExpireWhenNextQueuedToastReplacesIt() async throws {
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(80),
            announcer: AccessibilityAnnouncer { _, _ in },
            isVoiceOverEnabled: { false }
        )

        coordinator.showUndo(message: "First") {}
        coordinator.showUndo(message: "Second") {}
        coordinator.setToastHovered(true)

        coordinator.dismissToast()
        XCTAssertEqual(coordinator.currentToast?.message, "Second")
        XCTAssertTrue(coordinator.isToastTimerPaused, "the pointer is still on the banner")
        try await Task.sleep(for: .milliseconds(240))
        XCTAssertEqual(coordinator.currentToast?.message, "Second", "a toast under the pointer must not expire")

        // The banner reports hover end (or disappearance); the remaining time then runs out.
        coordinator.setToastHovered(false)
        try await Task.sleep(for: .milliseconds(240))
        XCTAssertNil(coordinator.currentToast)
    }

    func testUndoToastSuspendsAutoDismissWhenVoiceOverEnabled() async throws {
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(60),
            announcer: AccessibilityAnnouncer { _, _ in },
            isVoiceOverEnabled: { true }
        )

        coordinator.showUndo(message: "Excluded “Acme”.") {}
        XCTAssertTrue(coordinator.isToastTimerPaused)
        try await Task.sleep(for: .milliseconds(180))
        XCTAssertNotNil(coordinator.currentToast)

        coordinator.dismissToast()
        XCTAssertNil(coordinator.currentToast)
    }

    /// PR #707 review: a toast shown while VoiceOver is on has no timer; turning VoiceOver off
    /// must start it (and let the queue advance) without a hover or focus change.
    func testUndoToastResumesExpirationWhenVoiceOverTurnsOff() async throws {
        var voiceOver = true
        var announced: [String] = []
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(60),
            announcer: AccessibilityAnnouncer { message, _ in announced.append(message) },
            isVoiceOverEnabled: { voiceOver },
            observesVoiceOverChanges: false
        )

        coordinator.showUndo(message: "First") {}
        coordinator.showUndo(message: "Second") {}
        try await Task.sleep(for: .milliseconds(180))
        XCTAssertEqual(coordinator.currentToast?.message, "First", "paused while VoiceOver is on")

        voiceOver = false
        coordinator.voiceOverStatusChanged()
        XCTAssertFalse(coordinator.isToastTimerPaused)
        // Wait (bounded) for the first toast to expire and the queue to present the second.
        let deadline = ContinuousClock.now + .seconds(10)
        while announced.count < 2, ContinuousClock.now < deadline {
            try await Task.sleep(for: .milliseconds(10))
        }
        XCTAssertEqual(announced.count, 2, "the first toast expires and the queue advances")
        XCTAssertNotEqual(coordinator.currentToast?.message, "First")
    }

    /// Keep Open stays separate from VoiceOver: turning VoiceOver off does not re-arm a kept-open toast.
    func testUndoToastKeptOpenStaysOpenWhenVoiceOverTurnsOff() async throws {
        var voiceOver = true
        let coordinator = FeedbackCoordinator(
            undoTimeout: .milliseconds(60),
            announcer: AccessibilityAnnouncer { _, _ in },
            isVoiceOverEnabled: { voiceOver },
            observesVoiceOverChanges: false
        )

        coordinator.showUndo(message: "Kept") {}
        coordinator.keepCurrentToastOpen()
        voiceOver = false
        coordinator.voiceOverStatusChanged()
        XCTAssertTrue(coordinator.isToastTimerPaused)
        try await Task.sleep(for: .milliseconds(180))
        XCTAssertEqual(coordinator.currentToast?.message, "Kept", "a kept-open toast does not expire")
    }

    func testUndoToastKeyShortcutGuardsTextEditingAndSheets() {
        XCTAssertEqual(
            UndoToastKey.action(keyCode: 6, flags: .command, characters: "z", isRepeat: false, textEditing: false, sheet: false),
            .undo
        )
        XCTAssertNil(
            UndoToastKey.action(keyCode: 6, flags: .command, characters: "z", isRepeat: false, textEditing: true, sheet: false),
            "⌘Z must not hijack text editing in focused text fields"
        )
        XCTAssertNil(
            UndoToastKey.action(keyCode: 6, flags: .command, characters: "z", isRepeat: false, textEditing: false, sheet: true),
            "⌘Z must yield while a modal sheet is attached"
        )
        XCTAssertNil(
            UndoToastKey.action(keyCode: 6, flags: .command, characters: "z", isRepeat: true, textEditing: false, sheet: false)
        )
        XCTAssertNil(
            UndoToastKey.action(keyCode: 6, flags: [.command, .shift], characters: "z", isRepeat: false, textEditing: false, sheet: false)
        )
        XCTAssertEqual(
            UndoToastKey.action(keyCode: UndoToastKey.escapeKeyCode, flags: [], characters: "\u{1B}", isRepeat: false, textEditing: false, sheet: false),
            .dismiss
        )
        XCTAssertNil(
            UndoToastKey.action(keyCode: UndoToastKey.escapeKeyCode, flags: [], characters: "\u{1B}", isRepeat: false, textEditing: true, sheet: false),
            "Escape must not hijack focused text field editing"
        )
        XCTAssertNil(
            UndoToastKey.action(keyCode: UndoToastKey.escapeKeyCode, flags: [], characters: "\u{1B}", isRepeat: false, textEditing: false, sheet: true)
        )
    }

    func testInlineErrorBannerAnnouncesOnAppearAndUpdateAndSupportsOptOut() {
        let withHint = UserFacingError(
            message: "Could not save changes.",
            recoveryHint: "Try again in a moment."
        )
        XCTAssertEqual(
            InlineErrorBanner.announcementText(for: withHint),
            "Could not save changes. Try again in a moment."
        )

        var announced: [String] = []
        let announcer = AccessibilityAnnouncer { message, _ in
            announced.append(message)
        }

        let host = NSHostingView(
            rootView: InlineErrorBanner(error: withHint, announcer: announcer)
                .frame(width: 480)
        )
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 480, height: 140),
            styleMask: [.titled],
            backing: .buffered,
            defer: true
        )
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(announced, ["Could not save changes. Try again in a moment."])

        let updated = UserFacingError(
            message: "Network connection failed",
            recoveryHint: "Check your connection."
        )
        host.rootView = InlineErrorBanner(error: updated, announcer: announcer).frame(width: 480)
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(
            announced,
            [
                "Could not save changes. Try again in a moment.",
                "Network connection failed. Check your connection.",
            ]
        )

        // Opting out (used by ResumePreviewPane) prevents duplicate announcements.
        var silentAnnounced: [String] = []
        let silentHost = NSHostingView(
            rootView: InlineErrorBanner(
                message: ResumeHTMLGuard.ruleCompilationFailureMessage,
                announce: false,
                announcer: AccessibilityAnnouncer { message, _ in silentAnnounced.append(message) }
            )
            .frame(width: 480)
        )
        window.contentView = silentHost
        silentHost.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertTrue(silentAnnounced.isEmpty)
    }

    func testAccessibleStatusMessageAnnouncesOnAppearAndChangeAndSupportsOptOut() {
        var announced: [String] = []
        let announcer = AccessibilityAnnouncer { message, _ in
            announced.append(message)
        }

        let host = NSHostingView(
            rootView: AnyView(
                AccessibleStatusMessage("Saved target_summary.", systemImage: "checkmark.circle.fill", tint: .green)
                    .environment(\.accessibilityAnnouncer, announcer)
                    .frame(width: 420)
            )
        )
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 420, height: 100),
            styleMask: [.titled],
            backing: .buffered,
            defer: true
        )
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(announced, ["Saved target_summary."])

        host.rootView = AnyView(
            AccessibleStatusMessage("Drafted with Claude from 4 knowledge-base entries.", font: .callout, selectable: true)
                .environment(\.accessibilityAnnouncer, announcer)
                .frame(width: 420)
        )
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(
            announced,
            [
                "Saved target_summary.",
                "Drafted with Claude from 4 knowledge-base entries.",
            ]
        )

        var silentAnnounced: [String] = []
        let silentHost = NSHostingView(
            rootView: AccessibleStatusMessage(
                "Silent status",
                announce: false,
                announcer: AccessibilityAnnouncer { message, _ in silentAnnounced.append(message) }
            )
            .frame(width: 420)
        )
        window.contentView = silentHost
        silentHost.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertTrue(silentAnnounced.isEmpty)
    }

    func testAccessibleLimitCounterAnnouncesOnlyOnExceededTransitions() {
        XCTAssertEqual(
            AccessibleLimitCounter.countText(count: 120, limit: 500, unitPlural: "bytes"),
            "120 of 500 bytes"
        )
        XCTAssertEqual(
            AccessibleLimitCounter.countText(count: 12, limit: 50, unitPlural: "entries", showUnitInCount: false),
            "12 of 50"
        )
        XCTAssertEqual(
            AccessibleLimitCounter.overLimitText(excess: 1, unitSingular: "byte", unitPlural: "bytes"),
            "Over limit by 1 byte"
        )
        XCTAssertEqual(
            AccessibleLimitCounter.overLimitText(excess: 3, unitSingular: "entry", unitPlural: "entries"),
            "Over limit by 3 entries"
        )
        XCTAssertNil(
            AccessibleLimitCounter.transitionAnnouncement(
                wasExceeded: nil,
                isExceeded: false,
                count: 10,
                limit: 100,
                unitSingular: "byte",
                unitPlural: "bytes"
            )
        )
        XCTAssertNil(
            AccessibleLimitCounter.transitionAnnouncement(
                wasExceeded: true,
                isExceeded: true,
                count: 112,
                limit: 100,
                unitSingular: "byte",
                unitPlural: "bytes"
            ),
            "staying over limit must not spam VoiceOver on every keystroke"
        )

        var announced: [String] = []
        let announcer = AccessibilityAnnouncer { message, _ in
            announced.append(message)
        }

        let host = NSHostingView(
            rootView: AccessibleLimitCounter(
                count: 50,
                limit: 100,
                unitSingular: "byte",
                unitPlural: "bytes",
                announcer: announcer
            )
            .frame(width: 320)
        )
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 320, height: 80),
            styleMask: [.titled],
            backing: .buffered,
            defer: true
        )
        window.contentView = host
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertTrue(announced.isEmpty, "initial under-limit render must not announce")

        // Still under limit: no announcement.
        host.rootView = AccessibleLimitCounter(
            count: 85,
            limit: 100,
            unitSingular: "byte",
            unitPlural: "bytes",
            announcer: announcer
        )
        .frame(width: 320)
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertTrue(announced.isEmpty)

        // Crossing over limit announces once.
        host.rootView = AccessibleLimitCounter(
            count: 105,
            limit: 100,
            unitSingular: "byte",
            unitPlural: "bytes",
            announcer: announcer
        )
        .frame(width: 320)
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(announced, ["Over limit by 5 bytes"])

        // Typing further while over limit does not repeat announcements.
        host.rootView = AccessibleLimitCounter(
            count: 112,
            limit: 100,
            unitSingular: "byte",
            unitPlural: "bytes",
            announcer: announcer
        )
        .frame(width: 320)
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(announced, ["Over limit by 5 bytes"])

        // Returning within limit announces recovery once.
        host.rootView = AccessibleLimitCounter(
            count: 95,
            limit: 100,
            unitSingular: "byte",
            unitPlural: "bytes",
            announcer: announcer
        )
        .frame(width: 320)
        host.layoutSubtreeIfNeeded()
        RunLoop.main.run(until: Date().addingTimeInterval(0.2))
        XCTAssertEqual(
            announced,
            [
                "Over limit by 5 bytes",
                "Within limit, 95 of 100 bytes",
            ]
        )
    }

    func testRetriageAndBatchPhaseAnnouncementsAndSaveLimitGuards() {
        // Single-job retriage phase announcements
        XCTAssertNil(RetriageSection.phaseAnnouncement(for: .idle))
        XCTAssertEqual(
            RetriageSection.phaseAnnouncement(for: .estimating(key: "fx:1")),
            "Asking Vani what this would cost. Nothing is spent yet."
        )
        XCTAssertEqual(
            RetriageSection.phaseAnnouncement(for: .running(key: "fx:1", cancelling: false)),
            "Asking Sonnet."
        )
        XCTAssertEqual(
            RetriageSection.phaseAnnouncement(for: .running(key: "fx:1", cancelling: true)),
            "Stopping Sonnet re-triage."
        )
        let result = RetriageResult(
            key: "fx:1",
            before: RetriageRanking(),
            after: RetriageRanking()
        )
        XCTAssertEqual(
            RetriageSection.phaseAnnouncement(for: .succeeded(key: "fx:1", result: result, at: Date())),
            "Sonnet re-triage finished. No readings changed."
        )
        XCTAssertNil(
            RetriageSection.phaseAnnouncement(
                for: .failed(key: "fx:1", failure: RetriageFailure(code: "provider", message: "offline"))
            ),
            "InlineErrorBanner announces single-job retriage failures without duplication"
        )
        XCTAssertEqual(
            RetriageSection.phaseAnnouncement(
                for: .cleared(key: "fx:1", result: RetriageCleared(key: "fx:1", hadManual: true), relevanceBefore: nil)
            ),
            "Sonnet's reading was cleared."
        )

        // Batch retriage phase announcements
        XCTAssertNil(RetriageBatchBanner.phaseAnnouncement(for: .idle))
        XCTAssertEqual(
            RetriageBatchBanner.phaseAnnouncement(for: .estimating(count: 3)),
            "Asking Vani what reading 3 roles would cost. Nothing is spent yet."
        )
        XCTAssertEqual(
            RetriageBatchBanner.phaseAnnouncement(for: .running(total: 3, cancelling: false)),
            "Starting Sonnet re-triage for 3 roles."
        )
        XCTAssertEqual(
            RetriageBatchBanner.phaseAnnouncement(for: .running(total: 3, cancelling: true)),
            "Stopping batch Sonnet re-triage."
        )
        let summary = RetriageBatchSummary(kept: 3, failed: 0, notAsked: 0, skipped: 0, changed: 1)
        XCTAssertEqual(
            RetriageBatchBanner.phaseAnnouncement(for: .finished(summary)),
            RetriageBatchPresentation.summaryLine(summary)
        )
        let failedAnnouncement = RetriageBatchBanner.phaseAnnouncement(
            for: .failed(RetriageFailure(code: "provider", message: "offline")),
            keptBeforeFailure: 2
        )
        XCTAssertNotNil(failedAnnouncement)
        XCTAssertTrue(failedAnnouncement?.contains("2 readings were kept before it failed.") == true)

        // Onboarding step announcements and byte-limit Save guards
        XCTAssertEqual(OnboardingWizardSheet.stepAnnouncement(for: .targetSummary), "2. Target summary")
        XCTAssertTrue(OnboardingWizardSheet.canSaveTargetSummary(byteCount: 100, maxBytes: 100, busy: false))
        XCTAssertFalse(OnboardingWizardSheet.canSaveTargetSummary(byteCount: 101, maxBytes: 100, busy: false))
        XCTAssertFalse(OnboardingWizardSheet.canSaveTargetSummary(byteCount: 50, maxBytes: 100, busy: true))

        XCTAssertTrue(
            SettingsView.canSaveMotivationNotes(byteCount: 100, maxBytes: 100, busy: false, hasLoaded: true, isUnchanged: false)
        )
        XCTAssertFalse(
            SettingsView.canSaveMotivationNotes(byteCount: 101, maxBytes: 100, busy: false, hasLoaded: true, isUnchanged: false)
        )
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

    func testAppModelReloadWithBadDraftSettingsRaisesOneAlertNotOnePerReload() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("vani-feedback-dedupe-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        try Data("{bad".utf8).write(to: dir.appendingPathComponent("draft-settings.json"))
        let model = AppModel(store: BankStore(directory: dir), autoRegisterAgent: false, autoStartTimer: false)
        XCTAssertNotNil(model.draftSettingsProblem)
        let coordinator = FeedbackCoordinator()
        model.feedback = coordinator
        for _ in 0..<10 { model.reload() }
        model.actionError = model.actionError // an unchanged assignment raises nothing
        let raised = (coordinator.currentAlert.map { [$0] } ?? []) + coordinator.pendingAlerts
        XCTAssertEqual(raised.count, 1, "reload() re-sets the same draft settings problem; it must not stack alerts: \(raised.map(\.message))")
    }
}
