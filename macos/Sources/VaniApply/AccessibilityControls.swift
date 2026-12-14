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

/// A text field paired with a visible label that always attaches `.accessibilityLabel(label)`
/// so VoiceOver announces the field's purpose instead of an empty string or placeholder text.
struct AccessibleLabeledField<TrailingLabel: View>: View {
    enum Axis {
        case horizontal(labelWidth: CGFloat? = nil)
        case vertical
    }

    let label: String
    let prompt: String?
    @Binding var text: String
    let axis: Axis
    let fieldIdentifier: String?
    let trailingLabel: TrailingLabel

    init(
        _ label: String,
        prompt: String? = nil,
        text: Binding<String>,
        axis: Axis = .vertical,
        fieldIdentifier: String? = nil,
        @ViewBuilder trailingLabel: () -> TrailingLabel
    ) {
        precondition(!label.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, "AccessibleLabeledField requires a non-empty label")
        self.label = label
        self.prompt = prompt
        self._text = text
        self.axis = axis
        self.fieldIdentifier = fieldIdentifier
        self.trailingLabel = trailingLabel()
    }

    var body: some View {
        switch axis {
        case let .horizontal(labelWidth):
            HStack {
                Text(verbatim: label)
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .frame(width: labelWidth, alignment: .leading)
                field
            }
        case .vertical:
            VStack(alignment: .leading, spacing: 4) {
                HStack {
                    Text(verbatim: label)
                        .font(.subheadline.weight(.semibold))
                    Spacer()
                    trailingLabel
                }
                field
            }
        }
    }

    @ViewBuilder
    private var field: some View {
        let promptText = prompt.flatMap { $0.isEmpty ? nil : Text(verbatim: $0) }
        let input = TextField(label, text: $text, prompt: promptText)
            .labelsHidden()
            .textFieldStyle(.roundedBorder)
            .accessibilityLabel(label)
        if let fieldIdentifier {
            input.accessibilityIdentifier(fieldIdentifier)
        } else {
            input
        }
    }
}

extension AccessibleLabeledField where TrailingLabel == EmptyView {
    init(
        _ label: String,
        prompt: String? = nil,
        text: Binding<String>,
        axis: Axis = .vertical,
        fieldIdentifier: String? = nil
    ) {
        self.init(label, prompt: prompt, text: text, axis: axis, fieldIdentifier: fieldIdentifier) {
            EmptyView()
        }
    }
}

/// An icon-only disclosure toggle that wraps `AccessibleIconButton` and exposes its
/// expanded or collapsed state to VoiceOver via both value and selection trait.
struct AccessibleDisclosureButton: View {
    let label: String
    let systemImage: String
    let help: String?
    let isExpanded: Bool
    let action: () -> Void

    init(
        _ label: String,
        systemImage: String,
        help: String? = nil,
        isExpanded: Bool,
        action: @escaping () -> Void
    ) {
        self.label = label
        self.systemImage = systemImage
        self.help = help
        self.isExpanded = isExpanded
        self.action = action
    }

    var body: some View {
        AccessibleIconButton(label, systemImage: systemImage, help: help, action: action)
            .accessibilityValue(isExpanded ? "Expanded" : "Collapsed")
            .accessibilitySelectable(isExpanded)
    }
}

/// A paired move-up / move-down icon button group that enforces accessible labels,
/// tooltips, and disabled states at list boundaries.
struct ReorderControlPair: View {
    let itemName: String
    let canMoveUp: Bool
    let canMoveDown: Bool
    let isEnabled: Bool
    let moveUpHelp: String
    let moveDownHelp: String
    let onMoveUp: () -> Void
    let onMoveDown: () -> Void

    init(
        itemName: String,
        canMoveUp: Bool,
        canMoveDown: Bool,
        isEnabled: Bool = true,
        moveUpHelp: String? = nil,
        moveDownHelp: String? = nil,
        onMoveUp: @escaping () -> Void,
        onMoveDown: @escaping () -> Void
    ) {
        self.itemName = itemName
        self.canMoveUp = canMoveUp
        self.canMoveDown = canMoveDown
        self.isEnabled = isEnabled
        self.moveUpHelp = moveUpHelp ?? (canMoveUp ? "Move \(itemName) up." : "\(itemName) is already first.")
        self.moveDownHelp = moveDownHelp ?? (canMoveDown ? "Move \(itemName) down." : "\(itemName) is already last.")
        self.onMoveUp = onMoveUp
        self.onMoveDown = onMoveDown
    }

    var body: some View {
        AccessibleIconButton(
            "Move \(itemName) up",
            systemImage: "chevron.up",
            help: moveUpHelp,
            action: onMoveUp
        )
        .buttonStyle(.borderless)
        .disabled(!isEnabled || !canMoveUp)

        AccessibleIconButton(
            "Move \(itemName) down",
            systemImage: "chevron.down",
            help: moveDownHelp,
            action: onMoveDown
        )
        .buttonStyle(.borderless)
        .disabled(!isEnabled || !canMoveDown)
    }
}
