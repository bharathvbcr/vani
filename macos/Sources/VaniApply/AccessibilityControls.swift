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
                .foregroundStyle(copied ? SemanticTone.healthy.foreground : Color.secondary)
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

/// A standalone `ProgressView` spinner that requires an explicit non-empty
/// accessibility label at initialization so loading indicators are never
/// exposed unlabeled to VoiceOver (WCAG 2.2 SC 4.1.2, 4.1.3).
struct AccessibleSpinner: View {
    let label: String
    let controlSize: ControlSize?

    /// Returns the trimmed label when non-empty, or `nil` for blank strings.
    nonisolated static func validatedLabel(_ label: String) -> String? {
        let trimmed = label.trimmingCharacters(in: .whitespacesAndNewlines)
        return trimmed.isEmpty ? nil : trimmed
    }

    init(_ label: String, controlSize: ControlSize? = .small) {
        guard let validated = Self.validatedLabel(label) else {
            preconditionFailure("AccessibleSpinner requires a non-empty accessibility label")
        }
        self.label = validated
        self.controlSize = controlSize
    }

    var body: some View {
        if let controlSize {
            ProgressView()
                .controlSize(controlSize)
                .accessibilityLabel(label)
        } else {
            ProgressView()
                .accessibilityLabel(label)
        }
    }
}

/// Text label used by the string-backed `InlineLoadingStatus` convenience initializer.
struct InlineLoadingText: View {
    let message: String
    let font: Font?
    let secondary: Bool

    var body: some View {
        Text(verbatim: message)
            .font(font)
            .foregroundStyle(secondary ? AnyShapeStyle(.secondary) : AnyShapeStyle(.primary))
    }
}

/// Pairs a decorative small `ProgressView` (hidden from VoiceOver via `.accessibilityHidden(true)`)
/// with visible status text so assistive technologies announce each loading state once
/// with full context (WCAG 2.2 SC 4.1.2, 4.1.3).
struct InlineLoadingStatus<Content: View>: View {
    let alignment: VerticalAlignment
    let spacing: CGFloat
    let content: Content

    init(
        alignment: VerticalAlignment = .center,
        spacing: CGFloat = 8,
        @ViewBuilder content: () -> Content
    ) {
        self.alignment = alignment
        self.spacing = spacing
        self.content = content()
    }

    var body: some View {
        HStack(alignment: alignment, spacing: spacing) {
            ProgressView()
                .controlSize(.small)
                .accessibilityHidden(true)
            content
        }
    }
}

extension InlineLoadingStatus where Content == InlineLoadingText {
    init(
        _ message: String,
        font: Font? = nil,
        secondary: Bool = true,
        alignment: VerticalAlignment = .center,
        spacing: CGFloat = 8
    ) {
        guard let validated = AccessibleSpinner.validatedLabel(message) else {
            preconditionFailure("InlineLoadingStatus requires a non-empty status message")
        }
        self.init(alignment: alignment, spacing: spacing) {
            InlineLoadingText(message: validated, font: font, secondary: secondary)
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

private struct SemanticForegroundModifier: ViewModifier {
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    let tone: SemanticTone

    func body(content: Content) -> some View {
        content.foregroundStyle(tone.foreground(for: colorSchemeContrast))
    }
}

private struct SemanticSurfaceModifier<S: InsettableShape>: ViewModifier {
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    @Environment(\.backgroundProminence) private var backgroundProminence
    let tone: SemanticTone
    let shape: S
    let alwaysBordered: Bool
    let adaptsToSelection: Bool

    func body(content: Content) -> some View {
        let selected = adaptsToSelection && backgroundProminence == .increased
        let increased = colorSchemeContrast == .increased
        let fill: Color = selected ? Color.white.opacity(0.22) : tone.surfaceFill(for: colorSchemeContrast)
        let stroke: Color = selected ? Color.white.opacity(0.65) : tone.border(for: colorSchemeContrast)
        let showBorder = selected ? increased : (alwaysBordered || increased)

        content
            .background(fill, in: shape)
            .overlay {
                if showBorder {
                    shape.strokeBorder(stroke, lineWidth: 1)
                }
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

    /// Applies a WCAG-verified `SemanticTone` foreground that automatically deepens to
    /// >= 7.0:1 when macOS Increase Contrast (`colorSchemeContrast == .increased`) is active.
    func semanticForeground(_ tone: SemanticTone) -> some View {
        modifier(SemanticForegroundModifier(tone: tone))
    }

    /// Paints a contrast-verified tinted surface for `tone` and adds an explicit 1pt border
    /// whenever `alwaysBordered` is true or macOS Increase Contrast is active. When
    /// `adaptsToSelection` is true, selected list rows (`backgroundProminence == .increased`)
    /// preserve their high-contrast white-on-accent treatment.
    func semanticSurface<S: InsettableShape>(
        _ tone: SemanticTone,
        in shape: S,
        alwaysBordered: Bool = false,
        adaptsToSelection: Bool = false
    ) -> some View {
        modifier(SemanticSurfaceModifier(
            tone: tone,
            shape: shape,
            alwaysBordered: alwaysBordered,
            adaptsToSelection: adaptsToSelection
        ))
    }
}

/// A text field paired with a visible label that always attaches `.accessibilityLabel(label)`
/// so VoiceOver announces the field's purpose instead of an empty string or placeholder text.
struct AccessibleLabeledField<TrailingLabel: View>: View {
    enum Axis: Equatable, Sendable {
        case horizontal(labelWidth: CGFloat? = nil)
        case vertical
    }

    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric(relativeTo: .caption) private var scaledLabelWidth: CGFloat

    let label: String
    let prompt: String?
    @Binding var text: String
    let axis: Axis
    let hasLabelWidth: Bool
    let fieldIdentifier: String?
    let trailingLabel: TrailingLabel

    /// Returns true when `AccessibleLabeledField` should render vertically:
    /// either `.vertical` was requested or `.horizontal` is promoted at
    /// accessibility text sizes so the label never clips (WCAG 2.2 SC 1.4.4).
    nonisolated static func usesVerticalFallback(
        for axis: Axis,
        dynamicTypeSize: DynamicTypeSize
    ) -> Bool {
        switch axis {
        case .vertical:
            return true
        case .horizontal:
            return dynamicTypeSize.isAccessibilitySize
        }
    }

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
        switch axis {
        case let .horizontal(labelWidth):
            self.hasLabelWidth = labelWidth != nil
            self._scaledLabelWidth = ScaledMetric(wrappedValue: labelWidth ?? 0, relativeTo: .caption)
        case .vertical:
            self.hasLabelWidth = false
            self._scaledLabelWidth = ScaledMetric(wrappedValue: 0, relativeTo: .caption)
        }
        self.fieldIdentifier = fieldIdentifier
        self.trailingLabel = trailingLabel()
    }

    var body: some View {
        switch axis {
        case .horizontal:
            if Self.usesVerticalFallback(for: axis, dynamicTypeSize: dynamicTypeSize) {
                VStack(alignment: .leading, spacing: 4) {
                    Text(verbatim: label)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                    field
                }
            } else {
                HStack {
                    Text(verbatim: label)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .frame(width: hasLabelWidth ? scaledLabelWidth : nil, alignment: .leading)
                    field
                }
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

/// Semantic visual tone for `AccessibleStatusBadge` and status borders, pairing a distinct
/// default SF Symbol with appearance- and contrast-aware colors that maintain at least 3:1
/// non-text contrast in Light, Dark, and Increased Contrast modes (WCAG 2.2 SC 1.4.1, 1.4.11).
enum AccessibleStatusTone: Equatable, Sendable {
    case neutral
    case info
    case success
    case warning
    case error

    var defaultSymbol: String {
        switch self {
        case .neutral: "circle.fill"
        case .info: "info.circle.fill"
        case .success: "checkmark.circle.fill"
        case .warning: "exclamationmark.triangle.fill"
        case .error: "exclamationmark.circle.fill"
        }
    }

    func borderColor(for colorScheme: ColorScheme, contrast: ColorSchemeContrast) -> Color {
        switch (self, colorScheme) {
        case (.neutral, _):
            return contrast == .increased ? Color.primary : Color.secondary
        case (.info, .light):
            return Color(red: 0.0, green: 0.35, blue: 0.74)
        case (.info, .dark):
            return Color(red: 0.42, green: 0.70, blue: 1.0)
        case (.success, .light):
            return Color(red: 0.08, green: 0.47, blue: 0.20)
        case (.success, .dark):
            return Color(red: 0.30, green: 0.85, blue: 0.48)
        case (.warning, .light):
            return Color(red: 0.65, green: 0.32, blue: 0.0)
        case (.warning, .dark):
            return Color(red: 1.0, green: 0.70, blue: 0.25)
        case (.error, .light):
            return Color(red: 0.75, green: 0.08, blue: 0.10)
        case (.error, .dark):
            return Color(red: 1.0, green: 0.41, blue: 0.38)
        @unknown default:
            return Color.primary
        }
    }

    func symbolColor(for colorScheme: ColorScheme, contrast: ColorSchemeContrast) -> Color {
        borderColor(for: colorScheme, contrast: contrast)
    }

    func fillColor(for colorScheme: ColorScheme, contrast: ColorSchemeContrast) -> Color {
        let opacity: Double = contrast == .increased ? 0.22 : 0.14
        return borderColor(for: colorScheme, contrast: contrast).opacity(opacity)
    }
}

/// A selectable capsule filter chip that pairs color with a leading checkmark icon,
/// semibold label weight, and contrast-aware border when selected (WCAG 2.2 SC 1.4.1, 1.4.11),
/// while preserving `.isSelected` via `.accessibilitySelectable(_:)` (WCAG 2.2 SC 4.1.2).
struct AccessibleSelectionChip: View {
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    let title: String
    let isSelected: Bool
    let tint: Color
    let action: () -> Void

    init(
        _ title: String,
        isSelected: Bool,
        tint: Color = .accentColor,
        action: @escaping () -> Void
    ) {
        self.title = title
        self.isSelected = isSelected
        self.tint = tint
        self.action = action
    }

    var body: some View {
        let increased = colorSchemeContrast == .increased
        let borderWidth: CGFloat = isSelected ? (increased ? 2.5 : 2) : (increased ? 1.5 : 1)
        let borderColor: Color = isSelected ? tint : Color.secondary.opacity(increased ? 0.85 : 0.5)
        let fillColor: Color = isSelected ? tint.opacity(increased ? 0.24 : 0.16) : Color.clear

        Button(action: action) {
            HStack(spacing: 4) {
                if isSelected {
                    Image(systemName: "checkmark")
                        .font(.caption2.weight(.bold))
                        .foregroundStyle(tint)
                        .accessibilityHidden(true)
                }
                Text(verbatim: title)
                    .font(.caption.weight(isSelected ? .semibold : .medium))
                    .foregroundStyle(isSelected || increased ? Color.primary : Color.secondary)
                    .lineLimit(dynamicTypeSize.isAccessibilitySize ? 2 : 1)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 4)
            .background(fillColor, in: Capsule())
            .overlay(Capsule().strokeBorder(borderColor, lineWidth: borderWidth))
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .accessibleHitTarget(minWidth: 24, minHeight: 24)
        .accessibilitySelectable(isSelected)
    }
}

/// A compact status pill that pairs a semantic SF Symbol with short status text and
/// a contrast-aware border and fill (WCAG 2.2 SC 1.4.1, 1.4.11).
struct AccessibleStatusBadge: View {
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    let title: String
    let tone: AccessibleStatusTone
    let systemImage: String

    init(
        _ title: String,
        tone: AccessibleStatusTone,
        systemImage: String? = nil
    ) {
        self.title = title
        self.tone = tone
        self.systemImage = systemImage ?? tone.defaultSymbol
    }

    var body: some View {
        let borderColor = tone.borderColor(for: colorScheme, contrast: colorSchemeContrast)
        let symbolColor = tone.symbolColor(for: colorScheme, contrast: colorSchemeContrast)
        let fillColor = tone.fillColor(for: colorScheme, contrast: colorSchemeContrast)

        HStack(spacing: 4) {
            Image(systemName: systemImage)
                .font(.caption2.weight(.semibold))
                .foregroundStyle(symbolColor)
                .accessibilityHidden(true)
            Text(verbatim: title)
                .font(.caption2.weight(.semibold))
                .foregroundStyle(Color.primary)
                .lineLimit(dynamicTypeSize.isAccessibilitySize ? 2 : 1)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 3)
        .background(fillColor, in: Capsule())
        .overlay(
            Capsule().strokeBorder(
                borderColor,
                lineWidth: colorSchemeContrast == .increased ? 2 : 1.25
            )
        )
        .accessibilityElement(children: .combine)
    }
}
