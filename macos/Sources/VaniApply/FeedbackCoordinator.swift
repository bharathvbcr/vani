import AppKit
import Foundation
import Observation
import SwiftUI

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

/// A reversible action toast shown in a window's bottom overlay.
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

/// Isolated per-window feedback host owning one window's confirmation dialog, timed undo toast queue,
/// and modal sheet error scope stack.
@MainActor
@Observable
final class WindowFeedbackHost {
    let windowID: String

    /// Currently presented destructive confirmation request for this window, if any.
    private(set) var pendingConfirmation: DestructiveActionRequest?
    /// Currently visible undo toast for this window, if any.
    private(set) var currentToast: UndoToastItem?
    /// Additional undo toasts queued behind `currentToast` for this window.
    private(set) var pendingToasts: [UndoToastItem] = []

    @ObservationIgnored private let undoTimeout: Duration
    @ObservationIgnored private var toastTimer: Task<Void, Never>?
    @ObservationIgnored private var lastExecutedConfirmationID: UUID?
    @ObservationIgnored private var errorScopes: [ErrorScopeEntry] = []

    private struct ErrorScopeEntry {
        let id: UUID
        let sink: @MainActor (String) -> Void
    }

    init(windowID: String, undoTimeout: Duration = FeedbackCoordinator.defaultUndoTimeout) {
        self.windowID = windowID
        self.undoTimeout = undoTimeout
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

    /// Cancels the active timer, dismisses the current toast, and starts its undo action.
    @discardableResult
    func triggerUndo() -> Task<Void, Never>? {
        guard let item = currentToast else { return nil }
        toastTimer?.cancel()
        toastTimer = nil
        currentToast = nil
        return Task {
            await item.undo()
            self.advanceToastQueue()
        }
    }

    /// Cancels the active timer, dismisses the current toast, awaits its undo action, and advances the queue.
    func performUndo() async {
        guard let item = currentToast else { return }
        toastTimer?.cancel()
        toastTimer = nil
        currentToast = nil
        await item.undo()
        advanceToastQueue()
    }

    /// Dismisses the current toast manually, cancelling its timer and showing the next queued toast if any.
    func dismissToast() {
        toastTimer?.cancel()
        toastTimer = nil
        currentToast = nil
        advanceToastQueue()
    }

    private func presentToast(_ item: UndoToastItem) {
        currentToast = item
        startToastTimer(for: item.id)
    }

    private func advanceToastQueue() {
        guard currentToast == nil, !pendingToasts.isEmpty else { return }
        let next = pendingToasts.removeFirst()
        presentToast(next)
    }

    private func startToastTimer(for id: UUID) {
        toastTimer?.cancel()
        let timeout = undoTimeout
        toastTimer = Task { [weak self] in
            do {
                try await Task.sleep(for: timeout)
            } catch {
                return
            }
            guard let self, self.currentToast?.id == id else { return }
            self.toastTimer = nil
            self.currentToast = nil
            self.advanceToastQueue()
        }
    }

    // MARK: - Sheet error scopes

    /// Whether at least one modal sheet error scope is currently mounted in this window.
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

    /// Routes `message` to this window's topmost mounted sheet error scope, if one exists.
    @discardableResult
    func reportError(_ message: String) -> Bool {
        guard let top = errorScopes.last else { return false }
        top.sink(message)
        return true
    }

    /// Cancels any running timer and clears state when the window unregisters.
    func cleanup() {
        toastTimer?.cancel()
        toastTimer = nil
        pendingConfirmation = nil
        currentToast = nil
        pendingToasts.removeAll()
        errorScopes.removeAll()
    }
}

/// Multi-window feedback registry tracking isolated per-window hosts for destructive confirmations,
/// timed undo toasts, and modal sheet inline error routing.
@MainActor
@Observable
final class FeedbackCoordinator {
    static let defaultUndoTimeout: Duration = .seconds(8)
    static let mainWindowID = "main"

    static func studioWindowID(for key: String) -> String {
        "resume-studio:\(key)"
    }

    /// The currently active (focused) window ID for global model error routing.
    private(set) var activeWindowID: String

    @ObservationIgnored private let undoTimeout: Duration
    @ObservationIgnored private var hosts: [String: WindowFeedbackHost] = [:]
    @ObservationIgnored private var registrationOrder: [String] = []

    init(undoTimeout: Duration = FeedbackCoordinator.defaultUndoTimeout) {
        self.undoTimeout = undoTimeout
        self.activeWindowID = Self.mainWindowID
        let mainHost = WindowFeedbackHost(windowID: Self.mainWindowID, undoTimeout: undoTimeout)
        hosts[Self.mainWindowID] = mainHost
        registrationOrder = [Self.mainWindowID]
    }

    // MARK: - Window registry

    /// Returns the isolated host for `windowID`, creating one lazily if needed.
    func host(for windowID: String) -> WindowFeedbackHost {
        if let existing = hosts[windowID] {
            return existing
        }
        let created = WindowFeedbackHost(windowID: windowID, undoTimeout: undoTimeout)
        hosts[windowID] = created
        return created
    }

    /// Registers a window host and optionally marks it active.
    @discardableResult
    func registerWindow(_ windowID: String, makeActive: Bool = true) -> WindowFeedbackHost {
        let windowHost = host(for: windowID)
        if !registrationOrder.contains(windowID) {
            registrationOrder.append(windowID)
        }
        if makeActive {
            activeWindowID = windowID
        }
        return windowHost
    }

    /// Unregisters a window host, cleaning up its timers and falling back `activeWindowID`.
    func unregisterWindow(_ windowID: String) {
        if let removed = hosts.removeValue(forKey: windowID) {
            removed.cleanup()
        }
        registrationOrder.removeAll { $0 == windowID }
        if activeWindowID == windowID {
            activeWindowID = registrationOrder.last ?? Self.mainWindowID
        }
    }

    /// Marks `windowID` as the active window for error routing.
    func setActiveWindow(_ windowID: String) {
        _ = registerWindow(windowID, makeActive: true)
    }

    var registeredWindowIDs: [String] {
        registrationOrder
    }

    // MARK: - Main-window backward-compatible state accessors

    /// Currently presented destructive confirmation request in the main window, if any.
    var pendingConfirmation: DestructiveActionRequest? {
        host(for: Self.mainWindowID).pendingConfirmation
    }

    /// Currently visible undo toast in the main window, if any.
    var currentToast: UndoToastItem? {
        host(for: Self.mainWindowID).currentToast
    }

    /// Additional undo toasts queued behind `currentToast` in the main window.
    var pendingToasts: [UndoToastItem] {
        host(for: Self.mainWindowID).pendingToasts
    }

    // MARK: - Destructive confirmations

    func confirm(_ request: DestructiveActionRequest, in windowID: String = FeedbackCoordinator.mainWindowID) {
        host(for: windowID).confirm(request)
    }

    func confirm(
        title: String,
        message: String,
        confirmLabel: String,
        in windowID: String = FeedbackCoordinator.mainWindowID,
        action: @escaping @MainActor () async -> Void
    ) {
        host(for: windowID).confirm(
            title: title,
            message: message,
            confirmLabel: confirmLabel,
            action: action
        )
    }

    @discardableResult
    func performConfirmed(
        _ request: DestructiveActionRequest,
        in windowID: String = FeedbackCoordinator.mainWindowID
    ) -> Task<Void, Never>? {
        host(for: windowID).performConfirmed(request)
    }

    func confirmPending(in windowID: String = FeedbackCoordinator.mainWindowID) async {
        await host(for: windowID).confirmPending()
    }

    func cancelPending(in windowID: String = FeedbackCoordinator.mainWindowID) {
        host(for: windowID).cancelPending()
    }

    // MARK: - Undo toast queue

    func enqueueUndo(_ item: UndoToastItem, in windowID: String = FeedbackCoordinator.mainWindowID) {
        host(for: windowID).enqueueUndo(item)
    }

    func showUndo(
        message: String,
        undoLabel: String = "Undo",
        in windowID: String = FeedbackCoordinator.mainWindowID,
        undo: @escaping @MainActor () async -> Void
    ) {
        host(for: windowID).showUndo(message: message, undoLabel: undoLabel, undo: undo)
    }

    @discardableResult
    func triggerUndo(in windowID: String = FeedbackCoordinator.mainWindowID) -> Task<Void, Never>? {
        host(for: windowID).triggerUndo()
    }

    func performUndo(in windowID: String = FeedbackCoordinator.mainWindowID) async {
        await host(for: windowID).performUndo()
    }

    func dismissToast(in windowID: String = FeedbackCoordinator.mainWindowID) {
        host(for: windowID).dismissToast()
    }

    // MARK: - Sheet error scopes

    /// Whether the active window currently has at least one mounted modal sheet error scope.
    var hasActiveErrorScope: Bool {
        hosts[activeWindowID]?.hasActiveErrorScope ?? false
    }

    /// Whether `windowID` currently has at least one mounted modal sheet error scope.
    func hasActiveErrorScope(in windowID: String) -> Bool {
        hosts[windowID]?.hasActiveErrorScope ?? false
    }

    /// Pushes an error sink for a mounted modal sheet in `windowID` and returns a token for `popErrorScope`.
    @discardableResult
    func pushErrorScope(
        in windowID: String = FeedbackCoordinator.mainWindowID,
        _ sink: @escaping @MainActor (String) -> Void
    ) -> UUID {
        host(for: windowID).pushErrorScope(sink)
    }

    /// Removes the error scope identified by `id` from `windowID` (or across all hosts if omitted).
    func popErrorScope(_ id: UUID, in windowID: String? = nil) {
        if let windowID {
            hosts[windowID]?.popErrorScope(id)
        } else {
            for windowHost in hosts.values {
                windowHost.popErrorScope(id)
            }
        }
    }

    /// Routes `message` to the active window's topmost mounted sheet error scope, if one exists.
    /// Returns `true` if a sheet scope handled the error, or `false` to let the caller fall back
    /// to main-window alert presentation (`AppModel.actionError`).
    @discardableResult
    func reportError(_ message: String) -> Bool {
        hosts[activeWindowID]?.reportError(message) ?? false
    }

    /// Routes `message` to a specific window's topmost mounted sheet error scope, if one exists.
    @discardableResult
    func reportError(_ message: String, in windowID: String) -> Bool {
        hosts[windowID]?.reportError(message) ?? false
    }
}

// MARK: - Window ID Environment

private struct FeedbackWindowIDKey: EnvironmentKey {
    static let defaultValue: String = FeedbackCoordinator.mainWindowID
}

extension EnvironmentValues {
    var feedbackWindowID: String {
        get { self[FeedbackWindowIDKey.self] }
        set { self[FeedbackWindowIDKey.self] = newValue }
    }
}

// MARK: - Shared UI components & modifiers

/// Inline red error banner with a warning icon, used inside modal sheets.
struct InlineErrorBanner: View {
    let message: String
    var onDismiss: (() -> Void)? = nil

    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
                .foregroundStyle(.red)
                .accessibilityHidden(true)
            Text(message)
                .font(.callout)
                .foregroundStyle(.red)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            if let onDismiss {
                Button(action: onDismiss) {
                    Image(systemName: "xmark")
                        .font(.caption.weight(.semibold))
                        .foregroundStyle(.secondary)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Dismiss error")
            }
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.red.opacity(0.1), in: RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(.red.opacity(0.25)))
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("feedback.inlineError")
    }
}

/// Registers a modal sheet's error binding with the window's `FeedbackCoordinator` host while
/// the sheet is mounted, and pops it cleanly on disappear so subsequent errors fall back cleanly.
struct SheetErrorScope: ViewModifier {
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
    @Environment(\.feedbackWindowID) private var windowID
    @Binding var error: String?
    @State private var scopeID: UUID?

    func body(content: Content) -> some View {
        content
            .onAppear {
                guard scopeID == nil, let feedback else { return }
                scopeID = feedback.pushErrorScope(in: windowID) { message in
                    error = message
                }
            }
            .onDisappear {
                if let id = scopeID {
                    feedback?.popErrorScope(id, in: windowID)
                    scopeID = nil
                }
            }
    }
}

/// Bottom-aligned dismissible toast with an `Undo` action.
struct UndoToastBanner: View {
    let item: UndoToastItem
    let onUndo: () -> Void
    let onDismiss: () -> Void

    var body: some View {
        HStack(spacing: 12) {
            Text(item.message)
                .font(.callout)
                .lineLimit(2)
            Button(item.undoLabel, action: onUndo)
                .buttonStyle(.borderedProminent)
                .controlSize(.small)
                .accessibilityIdentifier("feedback.undoButton")
            Button(action: onDismiss) {
                Image(systemName: "xmark")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("Dismiss")
            .accessibilityIdentifier("feedback.undoDismiss")
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(.separator))
        .shadow(color: .black.opacity(0.15), radius: 8, y: 3)
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier("feedback.undoToast")
    }
}

/// Tracks when the enclosing `NSWindow` becomes key/main so `FeedbackCoordinator` knows which
/// window is active for error routing.
private struct WindowFocusObserver: NSViewRepresentable {
    let onActive: @MainActor () -> Void

    func makeCoordinator() -> Proxy { Proxy(onActive: onActive) }

    func makeNSView(context: Context) -> NSView {
        let view = HookView()
        view.onWindow = { window in
            context.coordinator.attach(to: window)
        }
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        context.coordinator.onActive = onActive
    }

    static func dismantleNSView(_ nsView: NSView, coordinator: Proxy) {
        coordinator.detach()
    }

    final class HookView: NSView {
        var onWindow: ((NSWindow?) -> Void)?
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            onWindow?(window)
        }
    }

    @MainActor
    final class Proxy {
        var onActive: @MainActor () -> Void
        private weak var window: NSWindow?
        nonisolated(unsafe) private var observers: [NSObjectProtocol] = []

        init(onActive: @escaping @MainActor () -> Void) {
            self.onActive = onActive
        }

        func attach(to window: NSWindow?) {
            guard self.window !== window else { return }
            detach()
            self.window = window
            guard let window else { return }
            if window.isKeyWindow || window.isMainWindow {
                onActive()
            }
            let center = NotificationCenter.default
            let names: [NSNotification.Name] = [
                NSWindow.didBecomeKeyNotification,
                NSWindow.didBecomeMainNotification,
            ]
            observers = names.map { name in
                center.addObserver(forName: name, object: window, queue: .main) { [weak self] _ in
                    Task { @MainActor in
                        self?.onActive()
                    }
                }
            }
        }

        func detach() {
            for observer in observers {
                NotificationCenter.default.removeObserver(observer)
            }
            observers.removeAll()
            window = nil
        }

        deinit {
            for observer in observers {
                NotificationCenter.default.removeObserver(observer)
            }
        }
    }
}

/// Hosts one window's isolated `WindowFeedbackHost` confirmation dialog and bottom-aligned undo toast overlay.
struct WindowFeedbackHostModifier: ViewModifier {
    let host: WindowFeedbackHost

    func body(content: Content) -> some View {
        content
            .confirmationDialog(
                host.pendingConfirmation?.title ?? "",
                isPresented: Binding(
                    get: { host.pendingConfirmation != nil },
                    set: { if !$0 { host.cancelPending() } }
                ),
                titleVisibility: .visible,
                presenting: host.pendingConfirmation
            ) { request in
                Button(request.confirmLabel, role: .destructive) {
                    host.performConfirmed(request)
                }
                Button("Cancel", role: .cancel) {
                    host.cancelPending()
                }
            } message: { request in
                Text(request.message)
            }
            .overlay(alignment: .bottom) {
                if let toast = host.currentToast {
                    UndoToastBanner(
                        item: toast,
                        onUndo: { host.triggerUndo() },
                        onDismiss: { host.dismissToast() }
                    )
                    .padding(.bottom, 16)
                    .padding(.horizontal, 20)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                }
            }
            .animation(.easeInOut(duration: 0.2), value: host.currentToast?.id)
    }
}

/// Registers a scene window with `FeedbackCoordinator`, tracks window focus, propagates
/// `\.feedbackWindowID`, and hosts that window's isolated confirmation dialog and undo toast overlay.
struct FeedbackHostModifier: ViewModifier {
    @Environment(FeedbackCoordinator.self) private var environmentCoordinator: FeedbackCoordinator?
    let explicitCoordinator: FeedbackCoordinator?
    let windowID: String

    private var coordinator: FeedbackCoordinator? {
        explicitCoordinator ?? environmentCoordinator
    }

    func body(content: Content) -> some View {
        if let coordinator {
            let host = coordinator.host(for: windowID)
            content
                .environment(\.feedbackWindowID, windowID)
                .modifier(WindowFeedbackHostModifier(host: host))
                .background {
                    WindowFocusObserver {
                        coordinator.setActiveWindow(windowID)
                    }
                    .frame(width: 0, height: 0)
                }
                .onAppear {
                    coordinator.registerWindow(windowID, makeActive: true)
                }
                .onDisappear {
                    coordinator.unregisterWindow(windowID)
                }
        } else {
            content
                .environment(\.feedbackWindowID, windowID)
        }
    }
}

extension View {
    func sheetErrorScope(_ error: Binding<String?>) -> some View {
        modifier(SheetErrorScope(error: error))
    }

    func feedbackHost(for windowID: String) -> some View {
        modifier(FeedbackHostModifier(explicitCoordinator: nil, windowID: windowID))
    }

    func feedbackHost(_ coordinator: FeedbackCoordinator, for windowID: String = FeedbackCoordinator.mainWindowID) -> some View {
        modifier(FeedbackHostModifier(explicitCoordinator: coordinator, windowID: windowID))
    }
}
