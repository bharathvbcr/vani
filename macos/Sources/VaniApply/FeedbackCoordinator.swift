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

    @ObservationIgnored private let undoTimeout: Duration
    @ObservationIgnored private var toastTimer: Task<Void, Never>?
    @ObservationIgnored private var lastExecutedConfirmationID: UUID?
    @ObservationIgnored private var errorScopes: [ErrorScopeEntry] = []

    private struct ErrorScopeEntry {
        let id: UUID
        let sink: @MainActor (String) -> Void
    }

    init(undoTimeout: Duration = FeedbackCoordinator.defaultUndoTimeout) {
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
}

// MARK: - Shared UI components & modifiers

/// Inline red error banner with a warning icon, used inside modal sheets.
struct InlineErrorBanner: View {
    let message: String
    var technicalDetails: String? = nil
    var onDismiss: (() -> Void)? = nil

    var body: some View {
        HStack(alignment: .top, spacing: 8) {
            Image(systemName: "exclamationmark.triangle.fill")
                .foregroundStyle(.red)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 6) {
                Text(message)
                    .font(.callout)
                    .foregroundStyle(.red)
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
                if let technicalDetails, !technicalDetails.isEmpty {
                    DisclosureGroup("Technical details") {
                        Text(verbatim: technicalDetails)
                            .font(.caption.monospaced())
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .font(.caption)
                    .foregroundStyle(.secondary)
                }
            }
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

/// Hosts `FeedbackCoordinator`'s single `.confirmationDialog` and bottom-aligned undo toast overlay.
struct FeedbackHostModifier: ViewModifier {
    let coordinator: FeedbackCoordinator

    func body(content: Content) -> some View {
        content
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
                        onUndo: { coordinator.triggerUndo() },
                        onDismiss: { coordinator.dismissToast() }
                    )
                    .padding(.bottom, 16)
                    .padding(.horizontal, 20)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                }
            }
            .animation(.easeInOut(duration: 0.2), value: coordinator.currentToast?.id)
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
