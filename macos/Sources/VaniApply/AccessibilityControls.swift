import AppKit
import SwiftUI

/// An icon-only button that requires an explicit accessibility label and applies
/// both `.accessibilityLabel` and `.help` so VoiceOver and hover tooltips stay in sync.
struct AccessibleIconButton: View {
    let label: String
    let systemImage: String
    let help: String
    let action: () -> Void

    init(
        _ label: String,
        systemImage: String,
        help: String? = nil,
        action: @escaping () -> Void
    ) {
        self.label = label
        self.systemImage = systemImage
        self.help = help ?? label
        self.action = action
    }

    var body: some View {
        Button(action: action) {
            Image(systemName: systemImage)
        }
        .accessibilityLabel(label)
        .help(help)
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

extension View {
    /// Exposes selection state to VoiceOver and the macOS Accessibility API without
    /// changing view identity when `isSelected` toggles.
    func accessibilitySelectable(_ isSelected: Bool) -> some View {
        self
            .accessibilityAddTraits(isSelected ? .isSelected : [])
            .accessibilityRemoveTraits(isSelected ? [] : .isSelected)
    }
}
