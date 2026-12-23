import AppKit
import Foundation
import Observation
import SwiftUI
import VaniApplyKit

/// A queued alert or notice presented through `FeedbackCoordinator`'s single host `.alert` modifier.
struct FeedbackAlertItem: Identifiable {
    let id = UUID()
    let title: String
    let error: UserFacingError?
    let message: String
    let retryLabel: String
    let onRetry: (@MainActor () async -> Void)?
    let onDismiss: (@MainActor () -> Void)?

    init(
        title: String = "Vani Apply",
        error: UserFacingError? = nil,
        message: String,
        retryLabel: String = "Retry",
        onRetry: (@MainActor () async -> Void)? = nil,
        onDismiss: (@MainActor () -> Void)? = nil
    ) {
        self.title = title
        self.error = error
        self.message = message
        self.retryLabel = retryLabel
        self.onRetry = onRetry
        self.onDismiss = onDismiss
    }

    /// Whether `other` would show the user the same alert: same title and message.
    func isSameAlert(as other: FeedbackAlertItem) -> Bool {
        title == other.title && message == other.message
    }

    var alertMessage: String {
        if let hint = error?.recoveryHint, !hint.isEmpty {
            return "\(message)\n\n\(hint)"
        }
        return message
    }
}

/// A pending destructive action presented through `FeedbackCoordinator`'s shared confirmation dialog.
struct DestructiveActionRequest: Identifiable {
    let id = UUID()
    let title: String
    let message: String
    let confirmLabel: String
    let action: @MainActor () async -> Void

    init(
        title: String,
        message: String,
        confirmLabel: String,
        action: @escaping @MainActor () async -> Void
    ) {
        self.title = title
        self.message = message
        self.confirmLabel = confirmLabel
        self.action = action
    }
}

/// A reversible action toast shown in the main window's bottom overlay.
struct UndoToastItem: Identifiable {
    let id = UUID()
    let message: String
    let undoLabel: String
    let undo: @MainActor () async -> Void

    init(
        message: String,
        undoLabel: String = "Undo",
        undo: @escaping @MainActor () async -> Void
    ) {
        self.message = message
        self.undoLabel = undoLabel
        self.undo = undo
    }
}

private extension Clock where Duration == Swift.Duration {
    /// Starts now; each call returns the time since.
    func stopwatch() -> () -> Swift.Duration {
        let start = now
        return { start.duration(to: now) }
    }
}

/// Shared main-window coordinator for destructive confirmation dialogs, timed undo toasts,
/// and modal sheet inline error routing.
@MainActor
@Observable
final class FeedbackCoordinator {
    static let defaultUndoTimeout: Duration = .seconds(8)

    /// Currently presented destructive confirmation request, if any.
    private(set) var pendingConfirmation: DestructiveActionRequest?
    /// Currently visible undo toast, if any.
    private(set) var currentToast: UndoToastItem?
    /// Additional undo toasts queued behind `currentToast`.
    private(set) var pendingToasts: [UndoToastItem] = []
    /// Currently presented alert or notice, if any.
    private(set) var currentAlert: FeedbackAlertItem?
    /// Additional alerts or notices queued behind `currentAlert`.
    private(set) var pendingAlerts: [FeedbackAlertItem] = []
    /// Whether the user explicitly disabled auto-dismiss for `currentToast`.
    private(set) var isToastKeptOpen = false

    @ObservationIgnored private let undoTimeout: Duration
    @ObservationIgnored private let clock: any Clock<Duration>
    @ObservationIgnored private let announcer: AccessibilityAnnouncer
    @ObservationIgnored private let isVoiceOverEnabled: @MainActor () -> Bool
    @ObservationIgnored private var isToastHovered = false
    @ObservationIgnored private var isToastFocused = false
    @ObservationIgnored private var toastRemainingDuration: Duration?
    /// Time since the running timer started, on `clock`.
    @ObservationIgnored private var toastTimerElapsed: (() -> Duration)?
    @ObservationIgnored private var toastTimer: Task<Void, Never>?
    @ObservationIgnored private var lastExecutedConfirmationID: UUID?
    @ObservationIgnored private var lastRetriedAlertID: UUID?
    @ObservationIgnored private var lastStatusAnnouncement: String?
    @ObservationIgnored private var errorScopes: [ErrorScopeEntry] = []
    @ObservationIgnored private var voiceOverObservation: NSKeyValueObservation?

    private struct ErrorScopeEntry {
        let id: UUID
        let sink: @MainActor (String) -> Void
    }

    init(
        undoTimeout: Duration = FeedbackCoordinator.defaultUndoTimeout,
        clock: any Clock<Duration> = ContinuousClock(),
        announcer: AccessibilityAnnouncer = .live,
        isVoiceOverEnabled: @escaping @MainActor () -> Bool = { NSWorkspace.shared.isVoiceOverEnabled },
        observesVoiceOverChanges: Bool = true
    ) {
        self.undoTimeout = undoTimeout
        self.clock = clock
        self.announcer = announcer
        self.isVoiceOverEnabled = isVoiceOverEnabled
        if observesVoiceOverChanges {
            // VoiceOver turning on or off changes `isToastTimerPaused` with no hover or focus
            // event: re-run the timer bookkeeping so a toast shown under VoiceOver expires (and
            // the queue advances) once VoiceOver is off.
            voiceOverObservation = NSWorkspace.shared.observe(\.isVoiceOverEnabled, options: [.new]) { [weak self] _, _ in
                Task { @MainActor [weak self] in
                    self?.voiceOverStatusChanged()
                }
            }
        }
    }

    // MARK: - Destructive confirmations

    func confirm(_ request: DestructiveActionRequest) {
        pendingConfirmation = request
    }

    func confirm(
        title: String,
        message: String,
        confirmLabel: String,
        action: @escaping @MainActor () async -> Void
    ) {
        confirm(DestructiveActionRequest(
            title: title,
            message: message,
            confirmLabel: confirmLabel,
            action: action
        ))
    }

    /// Consumes `request` synchronously and starts its async action once.
    /// Used by the SwiftUI confirmation dialog button to avoid races with `isPresented` dismissal.
    @discardableResult
    func performConfirmed(_ request: DestructiveActionRequest) -> Task<Void, Never>? {
        guard lastExecutedConfirmationID != request.id else { return nil }
        lastExecutedConfirmationID = request.id
        if pendingConfirmation?.id == request.id {
            pendingConfirmation = nil
        }
        return Task { await request.action() }
    }

    /// Consumes and awaits the currently pending confirmation request.
    func confirmPending() async {
        guard let request = pendingConfirmation else { return }
        guard lastExecutedConfirmationID != request.id else {
            pendingConfirmation = nil
            return
        }
        lastExecutedConfirmationID = request.id
        pendingConfirmation = nil
        await request.action()
    }

    /// Dismisses any pending confirmation without running its action.
    func cancelPending() {
        pendingConfirmation = nil
    }

    // MARK: - Undo toast queue

    func enqueueUndo(_ item: UndoToastItem) {
        if currentToast == nil {
            presentToast(item)
        } else {
            pendingToasts.append(item)
        }
    }

    func showUndo(
        message: String,
        undoLabel: String = "Undo",
        undo: @escaping @MainActor () async -> Void
    ) {
        enqueueUndo(UndoToastItem(message: message, undoLabel: undoLabel, undo: undo))
    }

    /// Whether automatic expiration of `currentToast` is currently paused or disabled.
    var isToastTimerPaused: Bool {
        isToastHovered || isToastFocused || isToastKeptOpen || isVoiceOverEnabled()
    }

    static func toastAnnouncement(for item: UndoToastItem) -> String {
        let message = item.message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !message.isEmpty else { return "\(item.undoLabel) available (Command Z)." }
        let separator = message.hasSuffix(".") || message.hasSuffix("!") || message.hasSuffix("?") ? " " : ". "
        return "\(message)\(separator)\(item.undoLabel) available (Command Z)."
    }

    /// Cancels the active timer, dismisses the current toast, and starts its undo action.
    @discardableResult
    func triggerUndo() -> Task<Void, Never>? {
        guard let item = currentToast else { return nil }
        clearCurrentToastState()
        return Task {
            await item.undo()
            self.advanceToastQueue()
        }
    }

    /// Cancels the active timer, dismisses the current toast, awaits its undo action, and advances the queue.
    func performUndo() async {
        guard let item = currentToast else { return }
        clearCurrentToastState()
        await item.undo()
        advanceToastQueue()
    }

    /// Dismisses the current toast manually, cancelling its timer and showing the next queued toast if any.
    func dismissToast() {
        clearCurrentToastState()
        advanceToastQueue()
    }

    /// Pauses the active toast timer while the pointer hovers over the banner and resumes remaining time when hover ends.
    func setToastHovered(_ hovered: Bool) {
        guard isToastHovered != hovered else { return }
        isToastHovered = hovered
        updateToastTimer()
    }

    /// Pauses the active toast timer while a control inside the banner has focus and resumes remaining time when focus leaves.
    func setToastFocused(_ focused: Bool) {
        guard isToastFocused != focused else { return }
        isToastFocused = focused
        updateToastTimer()
    }

    /// Applies the toast timer's pause or resume after VoiceOver turned on or off: turning it on
    /// pauses expiration with the remaining time kept, and turning it off resumes it (unless the
    /// toast is kept open, hovered, or focused).
    func voiceOverStatusChanged() {
        updateToastTimer()
    }

    /// Disables automatic expiration for the currently visible toast until the user activates Undo or Dismiss.
    func keepCurrentToastOpen() {
        guard currentToast != nil else { return }
        isToastKeptOpen = true
        updateToastTimer()
    }

    /// Hover and focus are left as the banner last reported them: the banner keeps its view identity
    /// when the next queued toast replaces this one, so no new hover or focus event arrives while the
    /// pointer or focus stays on it. The banner reports both as false when it disappears.
    private func clearCurrentToastState() {
        toastTimer?.cancel()
        toastTimer = nil
        currentToast = nil
        isToastKeptOpen = false
        toastRemainingDuration = nil
        toastTimerElapsed = nil
    }

    private func presentToast(_ item: UndoToastItem) {
        currentToast = item
        isToastKeptOpen = false
        toastRemainingDuration = undoTimeout
        toastTimerElapsed = nil
        announcer.announce(Self.toastAnnouncement(for: item))
        updateToastTimer()
    }

    private func advanceToastQueue() {
        guard currentToast == nil, !pendingToasts.isEmpty else { return }
        let next = pendingToasts.removeFirst()
        presentToast(next)
    }

    private func updateToastTimer() {
        guard let toast = currentToast else {
            toastTimer?.cancel()
            toastTimer = nil
            toastTimerElapsed = nil
            toastRemainingDuration = nil
            return
        }
        if isToastTimerPaused {
            if toastTimer != nil {
                toastTimer?.cancel()
                toastTimer = nil
                if let elapsed = toastTimerElapsed?(), let remaining = toastRemainingDuration {
                    toastRemainingDuration = remaining > elapsed ? (remaining - elapsed) : .zero
                }
                toastTimerElapsed = nil
            }
            return
        }
        guard toastTimer == nil else { return }
        let remaining = toastRemainingDuration ?? undoTimeout
        toastRemainingDuration = remaining
        toastTimerElapsed = clock.stopwatch()
        startToastTimer(for: toast.id, duration: remaining)
    }

    private func startToastTimer(for id: UUID, duration: Duration) {
        toastTimer?.cancel()
        toastTimer = Task { [weak self, clock] in
            if duration > .zero {
                do {
                    try await clock.sleep(for: duration)
                } catch {
                    return
                }
            }
            guard let self, self.currentToast?.id == id, !self.isToastTimerPaused else { return }
            self.clearCurrentToastState()
            self.advanceToastQueue()
        }
    }

    // MARK: - Sheet error scopes

    /// Whether at least one modal sheet error scope is currently mounted.
    var hasActiveErrorScope: Bool { !errorScopes.isEmpty }

    /// Pushes an error sink for a mounted modal sheet and returns a token for `popErrorScope(_:)`.
    @discardableResult
    func pushErrorScope(_ sink: @escaping @MainActor (String) -> Void) -> UUID {
        let id = UUID()
        errorScopes.append(ErrorScopeEntry(id: id, sink: sink))
        return id
    }

    /// Removes the error scope identified by `id`.
    func popErrorScope(_ id: UUID) {
        errorScopes.removeAll { $0.id == id }
    }

    /// Routes `message` to the topmost mounted sheet error scope, if one exists.
    /// Returns `true` if a sheet scope handled the error, or `false` to let the caller fall back
    /// to main-window alert presentation.
    @discardableResult
    func reportError(_ message: String) -> Bool {
        guard let top = errorScopes.last else { return false }
        top.sink(message)
        return true
    }

    // MARK: - Status announcements

    /// Announces a workflow status update or error to VoiceOver, deduplicating back-to-back
    /// identical messages (after trimming surrounding whitespace) so rapid state refreshes
    /// or view re-renders do not repeat the same utterance.
    func announceStatus(_ message: String) {
        let trimmed = message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, trimmed != lastStatusAnnouncement else { return }
        lastStatusAnnouncement = trimmed
        announcer.announce(trimmed)
    }

    // MARK: - Alert & notice queue

    /// The most alerts that wait behind the one on screen. A burst past it drops the oldest waiting
    /// alerts (never the one on screen), running their `onDismiss` so their owners clear their state:
    /// the newest failure is the one that describes the app as it is now.
    static let maxPendingAlerts = 8

    /// Enqueues an alert or notice in the main window's single presentation queue. An alert with the
    /// same title and message as the one on screen or one already waiting is not queued again: a
    /// repeated failure (a reload re-raising the same problem) shows once, not once per repeat.
    func presentAlert(_ item: FeedbackAlertItem) {
        if let current = currentAlert, current.isSameAlert(as: item) { return }
        if pendingAlerts.contains(where: { $0.isSameAlert(as: item) }) { return }
        guard currentAlert != nil else {
            currentAlert = item
            return
        }
        pendingAlerts.append(item)
        while pendingAlerts.count > Self.maxPendingAlerts {
            let dropped = pendingAlerts.removeFirst()
            dropped.onDismiss?()
        }
    }

    /// Enqueues a user-facing error alert with optional retry and dismiss callbacks.
    func presentError(
        _ error: UserFacingError,
        title: String = "Vani Apply",
        retryLabel: String = "Retry",
        onRetry: (@MainActor () async -> Void)? = nil,
        onDismiss: (@MainActor () -> Void)? = nil
    ) {
        presentAlert(FeedbackAlertItem(
            title: title,
            error: error,
            message: error.message,
            retryLabel: retryLabel,
            onRetry: onRetry,
            onDismiss: onDismiss
        ))
    }

    /// Enqueues an informational notice in the same presentation queue as error alerts,
    /// so simultaneous notices and errors never drop each other.
    func presentNotice(
        _ message: String,
        title: String = "Vani Apply",
        onDismiss: (@MainActor () -> Void)? = nil
    ) {
        presentAlert(FeedbackAlertItem(
            title: title,
            error: nil,
            message: message,
            onRetry: nil,
            onDismiss: onDismiss
        ))
    }

    /// Consumes `item` synchronously, advances the alert queue, and invokes `item.onRetry`
    /// at most once per alert item.
    @discardableResult
    func retryAlert(_ item: FeedbackAlertItem) -> Task<Void, Never>? {
        guard let onRetry = item.onRetry else { return nil }
        guard lastRetriedAlertID != item.id else { return nil }
        lastRetriedAlertID = item.id
        if currentAlert?.id == item.id {
            currentAlert = nil
            advanceAlertQueue()
        }
        item.onDismiss?()
        return Task { await onRetry() }
    }

    /// Consumes and awaits the retry action of `currentAlert` once, advancing the queue.
    func performRetryCurrentAlert() async {
        guard let item = currentAlert, let onRetry = item.onRetry else { return }
        guard lastRetriedAlertID != item.id else {
            currentAlert = nil
            advanceAlertQueue()
            return
        }
        lastRetriedAlertID = item.id
        currentAlert = nil
        advanceAlertQueue()
        item.onDismiss?()
        await onRetry()
    }

    /// Dismisses the currently presented alert or notice and advances to the next queued item.
    /// When `id` is provided, ignores the dismissal if `currentAlert` has already advanced to a different item.
    func dismissAlert(id: UUID? = nil) {
        if let id, currentAlert?.id != id { return }
        let dismissed = currentAlert
        currentAlert = nil
        dismissed?.onDismiss?()
        advanceAlertQueue()
    }

    private func advanceAlertQueue() {
        guard currentAlert == nil, !pendingAlerts.isEmpty else { return }
        currentAlert = pendingAlerts.removeFirst()
    }
}

// MARK: - Shared UI components & modifiers

/// Inline red error banner with a warning icon, optional Retry and Dismiss actions,
/// and a collapsible technical details disclosure.
struct InlineErrorBanner: View {
    @Environment(\.accessibilityAnnouncer) private var environmentAnnouncer
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast

    let error: UserFacingError
    var tone: SemanticTone = .problem
    var announce: Bool = true
    var announcer: AccessibilityAnnouncer? = nil
    var onRetry: (() -> Void)? = nil
    var onDismiss: (() -> Void)? = nil

    @State private var showDetails = false

    init(
        error: UserFacingError,
        tone: SemanticTone = .problem,
        announce: Bool = true,
        announcer: AccessibilityAnnouncer? = nil,
        onRetry: (() -> Void)? = nil,
        onDismiss: (() -> Void)? = nil
    ) {
        self.error = error
        self.tone = tone
        self.announce = announce
        self.announcer = announcer
        self.onRetry = onRetry
        self.onDismiss = onDismiss
    }

    init(
        message: String,
        tone: SemanticTone = .problem,
        announce: Bool = true,
        announcer: AccessibilityAnnouncer? = nil,
        onRetry: (() -> Void)? = nil,
        onDismiss: (() -> Void)? = nil
    ) {
        self.error = UserFacingError(message: message, canRetry: onRetry != nil)
        self.tone = tone
        self.announce = announce
        self.announcer = announcer
        self.onRetry = onRetry
        self.onDismiss = onDismiss
    }

    static func announcementText(for error: UserFacingError) -> String {
        let message = error.message.trimmingCharacters(in: .whitespacesAndNewlines)
        let hint = error.recoveryHint?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if message.isEmpty { return hint }
        if hint.isEmpty { return message }
        let separator = message.hasSuffix(".") || message.hasSuffix("!") || message.hasSuffix("?") ? " " : ". "
        return "\(message)\(separator)\(hint)"
    }

    private var currentAnnouncement: String {
        Self.announcementText(for: error)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .top, spacing: 8) {
                Image(systemName: "exclamationmark.triangle.fill")
                    .foregroundStyle(tone.foreground(for: colorSchemeContrast))
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 3) {
                    Text(verbatim: error.message)
                        .font(.callout)
                        .foregroundStyle(tone.foreground(for: colorSchemeContrast))
                        .textSelection(.enabled)
                        .fixedSize(horizontal: false, vertical: true)
                    if let hint = error.recoveryHint {
                        Text(verbatim: hint)
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                Spacer(minLength: 0)
                if let onRetry {
                    Button("Retry", action: onRetry)
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .accessibleHitTarget(minWidth: 24, minHeight: 24)
                        .accessibilityIdentifier("feedback.inlineErrorRetry")
                }
                if let onDismiss {
                    AccessibleIconButton(
                        "Dismiss error",
                        systemImage: "xmark",
                        minHitTarget: CGSize(width: 24, height: 24),
                        action: onDismiss
                    )
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .buttonStyle(.plain)
                    .accessibilityIdentifier("feedback.inlineErrorDismiss")
                }
            }
            if let detail = error.technicalDetail, !detail.isEmpty {
                DisclosureGroup("Details", isExpanded: $showDetails) {
                    HStack(alignment: .top, spacing: 8) {
                        Text(verbatim: detail)
                            .font(.caption.monospaced())
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                        Button("Copy") {
                            NSPasteboard.general.clearContents()
                            NSPasteboard.general.setString(detail, forType: .string)
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .accessibleHitTarget(minWidth: 24, minHeight: 24)
                        .accessibilityLabel("Copy technical details")
                        .accessibilityIdentifier("feedback.inlineErrorCopy")
                    }
                    .padding(.top, 4)
                }
                .font(.caption)
                .foregroundStyle(.secondary)
                .accessibilityIdentifier("feedback.inlineErrorDetails")
            }
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .semanticSurface(tone, in: RoundedRectangle(cornerRadius: 8), alwaysBordered: true)
        .accessibleInteractiveBanner()
        .accessibilityIdentifier("feedback.inlineError")
        .onAppear {
            guard announce else { return }
            (announcer ?? environmentAnnouncer).announce(currentAnnouncement)
        }
        .onChange(of: currentAnnouncement) { _, newAnnouncement in
            guard announce else { return }
            (announcer ?? environmentAnnouncer).announce(newAnnouncement)
        }
    }
}

/// Registers a modal sheet's error binding with `FeedbackCoordinator` while the sheet is mounted,
/// and pops it cleanly on disappear so subsequent main-window errors fall back to `ContentView.alert`.
struct SheetErrorScope: ViewModifier {
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
    @Binding var error: String?
    @State private var scopeID: UUID?

    func body(content: Content) -> some View {
        content
            .onAppear {
                guard scopeID == nil, let feedback else { return }
                scopeID = feedback.pushErrorScope { message in
                    error = message
                }
            }
            .onDisappear {
                if let id = scopeID {
                    feedback?.popErrorScope(id)
                    scopeID = nil
                }
            }
    }
}

/// Keyboard shortcuts for an active `UndoToastBanner`:
/// - `⌘Z` triggers the undo action when no text input is focused and no sheet is attached.
/// - `Escape` dismisses the toast when no text input is focused and no sheet is attached.
enum UndoToastKey {
    enum Action: Equatable {
        case undo
        case dismiss
    }

    static let escapeKeyCode: UInt16 = 53

    static func action(
        keyCode: UInt16,
        flags: NSEvent.ModifierFlags,
        characters: String?,
        isRepeat: Bool,
        textEditing: Bool,
        sheet: Bool
    ) -> Action? {
        guard !isRepeat, !textEditing, !sheet else { return nil }
        let modifiers = flags.intersection(.deviceIndependentFlagsMask)
        if modifiers == .command, characters?.lowercased() == "z" {
            return .undo
        }
        if modifiers.isEmpty, keyCode == escapeKeyCode {
            return .dismiss
        }
        return nil
    }

    static func action(for event: NSEvent) -> Action? {
        let focus = WindowKeyFocus.of(event.window)
        return action(
            keyCode: event.keyCode,
            flags: event.modifierFlags,
            characters: event.charactersIgnoringModifiers,
            isRepeat: event.isARepeat,
            textEditing: focus.textEditing,
            sheet: focus.sheet
        )
    }
}

/// Bottom-aligned dismissible toast with an `Undo` action, optional Keep Open control,
/// and hover/focus timer pausing.
struct UndoToastBanner: View {
    private enum ToastControl: Hashable {
        case undo
        case keepOpen
        case dismiss
    }

    let item: UndoToastItem
    var isKeptOpen: Bool = false
    let onUndo: () -> Void
    var onKeepOpen: (() -> Void)? = nil
    let onDismiss: () -> Void
    var onHoverChange: ((Bool) -> Void)? = nil
    var onFocusChange: ((Bool) -> Void)? = nil

    @FocusState private var focusedControl: ToastControl?

    var body: some View {
        HStack(spacing: 10) {
            Text(item.message)
                .font(.callout)
                .lineLimit(2)
            Button(item.undoLabel, action: onUndo)
                .buttonStyle(.borderedProminent)
                .controlSize(.small)
                .accessibleHitTarget(minWidth: 24, minHeight: 24)
                .focused($focusedControl, equals: .undo)
                .help("\(item.undoLabel) (⌘Z)")
                .accessibilityHint("Keyboard shortcut Command Z. Press Escape to dismiss.")
                .accessibilityIdentifier("feedback.undoButton")
            if let onKeepOpen {
                Button(isKeptOpen ? "Kept Open" : "Keep Open", action: onKeepOpen)
                    .buttonStyle(.bordered)
                    .controlSize(.small)
                    .accessibleHitTarget(minWidth: 24, minHeight: 24)
                    .disabled(isKeptOpen)
                    .focused($focusedControl, equals: .keepOpen)
                    .help(isKeptOpen ? "Auto-dismiss is disabled for this notice." : "Keep this undo notice open until you dismiss it.")
                    .accessibilityIdentifier("feedback.undoKeepOpen")
            }
            AccessibleIconButton(
                "Dismiss",
                systemImage: "xmark",
                help: "Dismiss (Escape)",
                minHitTarget: CGSize(width: 24, height: 24),
                action: onDismiss
            )
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            .buttonStyle(.plain)
            .focused($focusedControl, equals: .dismiss)
            .accessibilityIdentifier("feedback.undoDismiss")
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 8)
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(.separator))
        .shadow(color: .black.opacity(0.15), radius: 8, y: 3)
        .background(
            // Installed only while this toast is mounted in a window.
            WindowKeyDownMonitor(match: UndoToastKey.action(for:)) { action in
                switch action {
                case .undo: onUndo()
                case .dismiss: onDismiss()
                }
            }
        )
        .onHover { hovering in
            onHoverChange?(hovering)
        }
        .onChange(of: focusedControl) { _, newValue in
            onFocusChange?(newValue != nil)
        }
        .onDisappear {
            onHoverChange?(false)
            onFocusChange?(false)
        }
        .accessibleInteractiveBanner()
        .accessibilityIdentifier("feedback.undoToast")
    }
}

/// Hosts `FeedbackCoordinator`'s single `.confirmationDialog`, single queued `.alert`,
/// and bottom-aligned undo toast overlay.
struct FeedbackHostModifier: ViewModifier {
    let coordinator: FeedbackCoordinator

    func body(content: Content) -> some View {
        let activeAlertID = coordinator.currentAlert?.id
        content
            .alert(
                coordinator.currentAlert?.title ?? "Vani Apply",
                isPresented: Binding(
                    get: { coordinator.currentAlert != nil },
                    set: { if !$0, let activeAlertID { coordinator.dismissAlert(id: activeAlertID) } }
                ),
                presenting: coordinator.currentAlert
            ) { item in
                if item.onRetry != nil {
                    Button(item.retryLabel) {
                        coordinator.retryAlert(item)
                    }
                    Button("Dismiss", role: .cancel) {
                        coordinator.dismissAlert(id: item.id)
                    }
                } else {
                    Button("OK", role: .cancel) {
                        coordinator.dismissAlert(id: item.id)
                    }
                }
            } message: { item in
                Text(verbatim: item.alertMessage)
            }
            .confirmationDialog(
                coordinator.pendingConfirmation?.title ?? "",
                isPresented: Binding(
                    get: { coordinator.pendingConfirmation != nil },
                    set: { if !$0 { coordinator.cancelPending() } }
                ),
                titleVisibility: .visible,
                presenting: coordinator.pendingConfirmation
            ) { request in
                Button(request.confirmLabel, role: .destructive) {
                    coordinator.performConfirmed(request)
                }
                Button("Cancel", role: .cancel) {
                    coordinator.cancelPending()
                }
            } message: { request in
                Text(request.message)
            }
            .overlay(alignment: .bottom) {
                if let toast = coordinator.currentToast {
                    UndoToastBanner(
                        item: toast,
                        isKeptOpen: coordinator.isToastKeptOpen,
                        onUndo: { coordinator.triggerUndo() },
                        onKeepOpen: { coordinator.keepCurrentToastOpen() },
                        onDismiss: { coordinator.dismissToast() },
                        onHoverChange: { coordinator.setToastHovered($0) },
                        onFocusChange: { coordinator.setToastFocused($0) }
                    )
                    .padding(.bottom, 16)
                    .padding(.horizontal, 20)
                    .motionSafeTransition(.move(edge: .bottom).combined(with: .opacity))
                }
            }
            .motionSafeAnimation(.easeInOut(duration: 0.2), value: coordinator.currentToast?.id)
    }
}

extension View {
    func sheetErrorScope(_ error: Binding<String?>) -> some View {
        modifier(SheetErrorScope(error: error))
    }

    func feedbackHost(_ coordinator: FeedbackCoordinator) -> some View {
        modifier(FeedbackHostModifier(coordinator: coordinator))
    }
}
