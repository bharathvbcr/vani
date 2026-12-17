import AppKit
import SwiftUI

/// Shared, injectable VoiceOver announcement helper backed by macOS 14-compatible
/// `NSAccessibility.post(..., notification: .announcementRequested, ...)`.
struct AccessibilityAnnouncer: @unchecked Sendable {
    typealias Handler = @MainActor (_ message: String, _ element: Any?) -> Void

    static let live = AccessibilityAnnouncer(AccessibilityAnnouncer.defaultAnnounce)

    private let post: Handler

    init(_ post: @escaping Handler = AccessibilityAnnouncer.defaultAnnounce) {
        self.post = post
    }

    @MainActor
    func announce(_ message: String, element: Any? = nil) {
        let trimmed = message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        post(trimmed, element)
    }

    @MainActor
    static func defaultAnnounce(_ message: String, element: Any? = nil) {
        let trimmed = message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        let target: Any
        if let element {
            target = element
        } else if let app = NSApp {
            target = app
        } else {
            return
        }
        NSAccessibility.post(
            element: target,
            notification: .announcementRequested,
            userInfo: [
                .announcement: trimmed,
                .priority: NSAccessibilityPriorityLevel.high.rawValue,
            ]
        )
    }
}

private struct AccessibilityAnnouncerKey: EnvironmentKey {
    static let defaultValue: AccessibilityAnnouncer = .live
}

extension EnvironmentValues {
    var accessibilityAnnouncer: AccessibilityAnnouncer {
        get { self[AccessibilityAnnouncerKey.self] }
        set { self[AccessibilityAnnouncerKey.self] = newValue }
    }
}

/// Shared button style for inline and borderless icon controls that enforces
/// at least a 28x28pt hit target (Apple HIG macOS default, exceeding WCAG 2.2 SC 2.5.8),
/// a rounded hit shape, contrast-aware hover/pressed chrome, and Reduce Motion-safe transitions.
struct AccessibleIconButtonStyle: ButtonStyle {
    var minWidth: CGFloat = 28
    var minHeight: CGFloat = 28
    var cornerRadius: CGFloat = 6

    func makeBody(configuration: Configuration) -> some View {
        AccessibleIconButtonBody(
            configuration: configuration,
            minWidth: minWidth,
            minHeight: minHeight,
            cornerRadius: cornerRadius
        )
    }
}

private struct AccessibleIconButtonBody: View {
    @Environment(\.isEnabled) private var isEnabled
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    @State private var isHovering = false

    let configuration: ButtonStyleConfiguration
    let minWidth: CGFloat
    let minHeight: CGFloat
    let cornerRadius: CGFloat

    var body: some View {
        let shape = RoundedRectangle(cornerRadius: cornerRadius)
        configuration.label
            .frame(minWidth: minWidth, minHeight: minHeight)
            .background(fillColor, in: shape)
            .overlay {
                shape
                    .strokeBorder(borderColor, lineWidth: colorSchemeContrast == .increased ? 1.5 : 1)
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
            }
            .contentShape(shape)
            .opacity(isEnabled ? 1 : 0.45)
            .onHover { hovering in
                isHovering = hovering
            }
            .motionSafeAnimation(.easeOut(duration: 0.12), value: isHovering)
            .motionSafeAnimation(.easeOut(duration: 0.08), value: configuration.isPressed)
    }

    private var fillColor: Color {
        guard isEnabled else { return .clear }
        if configuration.isPressed {
            return Color.primary.opacity(colorSchemeContrast == .increased ? 0.20 : 0.14)
        }
        if isHovering {
            return Color.primary.opacity(colorSchemeContrast == .increased ? 0.14 : 0.08)
        }
        return .clear
    }

    private var borderColor: Color {
        guard isEnabled else { return .clear }
        if configuration.isPressed {
            return Color.primary.opacity(colorSchemeContrast == .increased ? 0.60 : 0.18)
        }
        if isHovering {
            return Color.primary.opacity(colorSchemeContrast == .increased ? 0.45 : 0.12)
        }
        return .clear
    }
}

extension ButtonStyle where Self == AccessibleIconButtonStyle {
    static var accessibleIcon: AccessibleIconButtonStyle { AccessibleIconButtonStyle() }

    static func accessibleIcon(
        minWidth: CGFloat = 28,
        minHeight: CGFloat = 28,
        cornerRadius: CGFloat = 6
    ) -> AccessibleIconButtonStyle {
        AccessibleIconButtonStyle(minWidth: minWidth, minHeight: minHeight, cornerRadius: cornerRadius)
    }
}

/// An icon-only button that requires an explicit accessibility label and applies
/// both `.accessibilityLabel` and `.help` so VoiceOver and hover tooltips stay in sync.
struct AccessibleIconButton: View {
    nonisolated static let defaultHitTarget = CGSize(width: 28, height: 28)

    let label: String
    let systemImage: String
    let help: String
    let minHitTarget: CGSize?
    let bordered: Bool
    let action: () -> Void

    init(
        _ label: String,
        systemImage: String,
        help: String? = nil,
        minHitTarget: CGSize? = AccessibleIconButton.defaultHitTarget,
        bordered: Bool = false,
        action: @escaping () -> Void
    ) {
        self.label = label
        self.systemImage = systemImage
        self.help = help ?? label
        self.minHitTarget = minHitTarget
        self.bordered = bordered
        self.action = action
    }

    var body: some View {
        let target = minHitTarget ?? Self.defaultHitTarget
        Group {
            if bordered {
                Button(action: action) {
                    Image(systemName: systemImage)
                        .accessibleHitTarget(minWidth: target.width, minHeight: target.height)
                }
            } else {
                Button(action: action) {
                    Image(systemName: systemImage)
                }
                .buttonStyle(AccessibleIconButtonStyle(minWidth: target.width, minHeight: target.height))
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

/// An icon-only clipboard copy button that flashes a green checkmark for 1.5 s,
/// keeps a stable accessibility label, exposes "Copied" as its value, and posts
/// a VoiceOver confirmation via `accessibilityAnnouncer` without shifting focus.
struct AccessibleCopyButton: View {
    @Environment(\.accessibilityAnnouncer) private var accessibilityAnnouncer

    let label: String
    let help: String
    let announcement: String
    let text: () -> String
    @State private var copied = false
    @State private var resetTask: Task<Void, Never>?

    init(
        _ label: String,
        help: String? = nil,
        announcement: String? = nil,
        text: @escaping () -> String
    ) {
        self.label = label
        self.help = help ?? label
        self.announcement = announcement ?? Self.defaultAnnouncement(for: label)
        self.text = text
    }

    init(
        _ label: String,
        help: String? = nil,
        announcement: String? = nil,
        text: String
    ) {
        self.init(label, help: help, announcement: announcement, text: { text })
    }

    nonisolated static func defaultAnnouncement(for label: String) -> String {
        let trimmed = label.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.lowercased().hasPrefix("copy ") {
            let subject = trimmed.dropFirst(5).trimmingCharacters(in: .whitespacesAndNewlines)
            if !subject.isEmpty {
                return "Copied \(subject)"
            }
        }
        return "Copied to clipboard"
    }

    @MainActor
    static func performCopy(
        text: String,
        announcement: String,
        announcer: AccessibilityAnnouncer,
        writeToPasteboard: (String) -> Void = { value in
            NSPasteboard.general.clearContents()
            NSPasteboard.general.setString(value, forType: .string)
        }
    ) {
        writeToPasteboard(text)
        announcer.announce(announcement)
    }

    var body: some View {
        Button {
            Self.performCopy(
                text: text(),
                announcement: announcement,
                announcer: accessibilityAnnouncer
            )
            copied = true
            resetTask?.cancel()
            resetTask = Task {
                try? await Task.sleep(for: .milliseconds(1500))
                guard !Task.isCancelled else { return }
                copied = false
            }
        } label: {
            Image(systemName: copied ? "checkmark" : "doc.on.doc")
                .foregroundStyle(copied ? .green : .secondary)
                .accessibleHitTarget(minWidth: 28, minHeight: 28)
        }
        .buttonStyle(AccessibleIconButtonStyle(minWidth: 28, minHeight: 28))
        .accessibilityLabel(label)
        .accessibilityValue(copied ? "Copied" : "")
        .help(help)
        .onDisappear {
            resetTask?.cancel()
            resetTask = nil
        }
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

private struct AccessibleFocusRingModifier: ViewModifier {
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    let isFocused: Bool
    let cornerRadius: CGFloat

    func body(content: Content) -> some View {
        content.overlay {
            RoundedRectangle(cornerRadius: cornerRadius)
                .strokeBorder(Color.accentColor, lineWidth: colorSchemeContrast == .increased ? 3 : 2)
                .opacity(isFocused ? 1 : 0)
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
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

    /// Renders a high-contrast accent outline around a custom `.focusable` surface
    /// whenever it holds keyboard focus (WCAG 2.2 SC 2.4.7).
    func accessibleFocusRing(isFocused: Bool, cornerRadius: CGFloat = 6) -> some View {
        modifier(AccessibleFocusRingModifier(isFocused: isFocused, cornerRadius: cornerRadius))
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

    /// Marks a title or section heading for VoiceOver and the macOS Accessibility API
    /// with both `.isHeader` and the requested semantic `AccessibilityHeadingLevel`.
    func accessibleHeading(_ level: AccessibilityHeadingLevel = .h2) -> some View {
        self
            .accessibilityAddTraits(.isHeader)
            .accessibilityHeading(level)
    }

    /// Marks a banner or status container that holds interactive controls (such as
    /// buttons) as an accessibility container (`.contain`) so VoiceOver exposes each
    /// child control independently instead of collapsing them via `.combine`.
    func accessibleInteractiveBanner() -> some View {
        accessibilityElement(children: .contain)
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
/// expanded or collapsed state to VoiceOver as its value ("Expanded" / "Collapsed"). It deliberately adds no
/// selection trait: VoiceOver would announce an expanded toggle as "selected", which it is not.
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
        AccessibleIconButton(
            label,
            systemImage: systemImage,
            help: help,
            minHitTarget: AccessibleIconButton.defaultHitTarget,
            action: action
        )
        .accessibilityValue(isExpanded ? "Expanded" : "Collapsed")
    }
}

/// A paired move-up / move-down icon button group that enforces accessible labels,
/// tooltips, 28x28pt hit targets, spaced grouping, and disabled states at list boundaries.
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
        HStack(spacing: 4) {
            AccessibleIconButton(
                "Move \(itemName) up",
                systemImage: "chevron.up",
                help: moveUpHelp,
                minHitTarget: AccessibleIconButton.defaultHitTarget,
                action: onMoveUp
            )
            .disabled(!isEnabled || !canMoveUp)

            AccessibleIconButton(
                "Move \(itemName) down",
                systemImage: "chevron.down",
                help: moveDownHelp,
                minHitTarget: AccessibleIconButton.defaultHitTarget,
                action: onMoveDown
            )
            .disabled(!isEnabled || !canMoveDown)
        }
        .fixedSize()
    }
}

/// Visual chrome variants for `AccessibleSectionCard`, preserving existing card and panel geometry.
enum AccessibleSectionCardStyle: Equatable {
    /// Bordered card with the header inside (`cardStyle(padding:cornerRadius:)`).
    case card(
        padding: CGFloat = 14,
        cornerRadius: CGFloat = 12,
        spacing: CGFloat = 10,
        fillsWidth: Bool = true,
        fillsHeight: Bool = false
    )
    /// Header placed above the bordered card (`PipelineView.Panel` style).
    case panel(
        padding: CGFloat = 12,
        cornerRadius: CGFloat = 12,
        headerSpacing: CGFloat = 8,
        contentSpacing: CGFloat = 6
    )
    /// Unbordered inline section (`ResumeStudioPanels.group` style).
    case plain(spacing: CGFloat = 6)
}

/// A titled section card or panel that guarantees a semantic heading via `.accessibleHeading(_:)`
/// while keeping optional captions, notes, and trailing controls free of heading traits.
struct AccessibleSectionCard<Content: View, Trailing: View>: View {
    let title: String
    let headingLevel: AccessibilityHeadingLevel
    let style: AccessibleSectionCardStyle
    let titleFont: Font
    let titleTint: Color?
    let symbol: String?
    let caption: String?
    let note: String?
    let trailing: Trailing
    let content: Content

    init(
        _ title: String,
        headingLevel: AccessibilityHeadingLevel = .h2,
        style: AccessibleSectionCardStyle = .card(),
        titleFont: Font = .headline,
        titleTint: Color? = nil,
        symbol: String? = nil,
        caption: String? = nil,
        note: String? = nil,
        @ViewBuilder trailing: () -> Trailing,
        @ViewBuilder content: () -> Content
    ) {
        self.title = title
        self.headingLevel = headingLevel
        self.style = style
        self.titleFont = titleFont
        self.titleTint = titleTint
        self.symbol = symbol
        self.caption = caption
        self.note = note
        self.trailing = trailing()
        self.content = content()
    }

    var body: some View {
        switch style {
        case let .card(padding, cornerRadius, spacing, fillsWidth, fillsHeight):
            VStack(alignment: .leading, spacing: spacing) {
                headerRow
                noteView
                content
            }
            .frame(
                maxWidth: fillsWidth ? .infinity : nil,
                maxHeight: fillsHeight ? .infinity : nil,
                alignment: fillsHeight ? .topLeading : .leading
            )
            .cardStyle(padding: padding, cornerRadius: cornerRadius)

        case let .panel(padding, cornerRadius, headerSpacing, contentSpacing):
            VStack(alignment: .leading, spacing: headerSpacing) {
                headerRow
                noteView
                VStack(alignment: .leading, spacing: contentSpacing) {
                    content
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .cardStyle(padding: padding, cornerRadius: cornerRadius)
            }

        case let .plain(spacing):
            VStack(alignment: .leading, spacing: spacing) {
                headerRow
                noteView
                content
            }
        }
    }

    @ViewBuilder
    private var headerRow: some View {
        if caption != nil || Trailing.self != EmptyView.self {
            HStack(alignment: caption != nil ? .firstTextBaseline : .center) {
                headingView
                Spacer(minLength: 8)
                if let caption {
                    Text(verbatim: caption)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                trailing
            }
        } else {
            headingView
        }
    }

    @ViewBuilder
    private var headingView: some View {
        if let symbol {
            if let titleTint {
                Label {
                    Text(verbatim: title)
                } icon: {
                    Image(systemName: symbol)
                }
                .font(titleFont)
                .foregroundStyle(titleTint)
                .accessibleHeading(headingLevel)
            } else {
                Label {
                    Text(verbatim: title)
                } icon: {
                    Image(systemName: symbol)
                }
                .font(titleFont)
                .accessibleHeading(headingLevel)
            }
        } else if let titleTint {
            Text(verbatim: title)
                .font(titleFont)
                .foregroundStyle(titleTint)
                .accessibleHeading(headingLevel)
        } else {
            Text(verbatim: title)
                .font(titleFont)
                .accessibleHeading(headingLevel)
        }
    }

    @ViewBuilder
    private var noteView: some View {
        if let note {
            Text(verbatim: note)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

extension AccessibleSectionCard where Trailing == EmptyView {
    init(
        _ title: String,
        headingLevel: AccessibilityHeadingLevel = .h2,
        style: AccessibleSectionCardStyle = .card(),
        titleFont: Font = .headline,
        titleTint: Color? = nil,
        symbol: String? = nil,
        caption: String? = nil,
        note: String? = nil,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            title,
            headingLevel: headingLevel,
            style: style,
            titleFont: titleFont,
            titleTint: titleTint,
            symbol: symbol,
            caption: caption,
            note: note,
            trailing: { EmptyView() },
            content: content
        )
    }
}
