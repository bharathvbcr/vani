import AppKit
import SwiftUI

/// An icon-only button that requires an explicit accessibility label and applies
/// both `.accessibilityLabel` and `.help` so VoiceOver and hover tooltips stay in sync.
struct AccessibleIconButton: View {
    let label: String
    let systemImage: String
    let help: String
    let minHitTarget: CGSize?
    let action: () -> Void

    init(
        _ label: String,
        systemImage: String,
        help: String? = nil,
        minHitTarget: CGSize? = nil,
        action: @escaping () -> Void
    ) {
        self.label = label
        self.systemImage = systemImage
        self.help = help ?? label
        self.minHitTarget = minHitTarget
        self.action = action
    }

    var body: some View {
        Button(action: action) {
            if let minHitTarget {
                Image(systemName: systemImage)
                    .accessibleHitTarget(minWidth: minHitTarget.width, minHeight: minHitTarget.height)
            } else {
                Image(systemName: systemImage)
            }
        }
        .accessibilityLabel(label)
        .help(help)
    }
}

/// A `TextEditor` wrapper that requires an explicit non-empty accessibility label
/// at initialization so free-text editors are never exposed unlabeled to VoiceOver.
struct AccessibleTextEditor: View {
    let label: String
    @Binding var text: String

    init(_ label: String, text: Binding<String>) {
        precondition(
            !label.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "AccessibleTextEditor requires a non-empty accessibility label"
        )
        self.label = label
        self._text = text
    }

    var body: some View {
        TextEditor(text: $text)
            .accessibilityLabel(label)
    }
}

/// An icon-only clipboard copy button that flashes a green checkmark for 1.5 s
/// while keeping a stable accessibility label and exposing "Copied" as its value.
struct AccessibleCopyButton: View {
    let label: String
    let help: String
    let text: () -> String
    @State private var copied = false

    init(
        _ label: String,
        help: String? = nil,
        text: @escaping () -> String
    ) {
        self.label = label
        self.help = help ?? label
        self.text = text
    }

    init(
        _ label: String,
        help: String? = nil,
        text: String
    ) {
        self.init(label, help: help, text: { text })
    }

    var body: some View {
        Button {
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(text(), forType: .string)
            copied = true
            Task {
                try? await Task.sleep(for: .milliseconds(1500))
                copied = false
            }
        } label: {
            Image(systemName: copied ? "checkmark" : "doc.on.doc")
                .foregroundStyle(copied ? .green : .secondary)
        }
        .buttonStyle(.borderless)
        .controlSize(.small)
        .accessibilityLabel(label)
        .accessibilityValue(copied ? "Copied" : "")
        .help(help)
    }
}

/// A labeled button that swaps its visual content for a small `ProgressView` while
/// busy without losing its descriptive VoiceOver label.
struct AccessibleBusyButton: View {
    let title: String
    let busyLabel: String
    let systemImage: String
    let isBusy: Bool
    let action: () -> Void

    init(
        _ title: String,
        busyLabel: String,
        systemImage: String,
        isBusy: Bool,
        action: @escaping () -> Void
    ) {
        self.title = title
        self.busyLabel = busyLabel
        self.systemImage = systemImage
        self.isBusy = isBusy
        self.action = action
    }

    var body: some View {
        Button(action: action) {
            if isBusy {
                ProgressView()
                    .controlSize(.small)
                    .accessibilityHidden(true)
            } else {
                Label(title, systemImage: systemImage)
            }
        }
        .accessibilityLabel(isBusy ? busyLabel : title)
    }
}

private struct MotionSafeAnimationModifier<V: Equatable>: ViewModifier {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let animation: Animation?
    let value: V

    func body(content: Content) -> some View {
        content.animation(reduceMotion ? nil : animation, value: value)
    }
}

private struct MotionSafeTransitionModifier: ViewModifier {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    let standard: AnyTransition
    let reduced: AnyTransition

    func body(content: Content) -> some View {
        content.transition(reduceMotion ? reduced : standard)
    }
}

/// Runs `body` with `animation` unless Reduce Motion is enabled, in which case
/// `body` executes immediately without animation.
@MainActor
func withMotionSafeAnimation<Result>(
    _ animation: Animation? = .default,
    reduceMotion: Bool,
    _ body: () throws -> Result
) rethrows -> Result {
    try withAnimation(reduceMotion ? nil : animation, body)
}

extension View {
    /// Exposes selection state to VoiceOver and the macOS Accessibility API without
    /// changing view identity when `isSelected` toggles.
    func accessibilitySelectable(_ isSelected: Bool) -> some View {
        self
            .accessibilityAddTraits(isSelected ? .isSelected : [])
            .accessibilityRemoveTraits(isSelected ? [] : .isSelected)
    }

    /// Expands the interactive hit target to at least `minWidth` × `minHeight`
    /// while keeping compact visuals centered inside the tappable rectangle.
    func accessibleHitTarget(minWidth: CGFloat = 24, minHeight: CGFloat = 24) -> some View {
        self
            .frame(minWidth: minWidth, minHeight: minHeight)
            .contentShape(Rectangle())
    }

    /// Applies `animation` when `value` changes, or suppresses animation when
    /// Reduce Motion is enabled.
    func motionSafeAnimation<V: Equatable>(_ animation: Animation?, value: V) -> some View {
        modifier(MotionSafeAnimationModifier(animation: animation, value: value))
    }

    /// Applies `standard` transition normally, or `reduced` (default `.identity`)
    /// when Reduce Motion is enabled.
    func motionSafeTransition(_ standard: AnyTransition, reduced: AnyTransition = .identity) -> some View {
        modifier(MotionSafeTransitionModifier(standard: standard, reduced: reduced))
    }
}
