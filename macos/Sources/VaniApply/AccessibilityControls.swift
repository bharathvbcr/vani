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

/// Deduplicates and throttles VoiceOver live-status announcements backed by `AccessibilityAnnouncer`
/// so rapid progress ticks never flood speech while distinct completion transitions still announce.
@MainActor
final class LiveStatusAnnouncementGate {
    private let announcer: AccessibilityAnnouncer
    private let minimumInterval: TimeInterval
    private let now: () -> TimeInterval
    private(set) var lastMessage: String?
    private(set) var lastAnnouncedAt: TimeInterval?

    init(
        announcer: AccessibilityAnnouncer = .live,
        minimumInterval: TimeInterval = 0.75,
        now: @escaping () -> TimeInterval = { ProcessInfo.processInfo.systemUptime }
    ) {
        self.announcer = announcer
        self.minimumInterval = max(0, minimumInterval)
        self.now = now
    }

    @discardableResult
    func post(
        _ message: String?,
        isCompletion: Bool = false,
        element: Any? = nil,
        using overrideAnnouncer: AccessibilityAnnouncer? = nil
    ) -> Bool {
        guard let trimmed = message?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return false
        }
        if trimmed == lastMessage {
            return false
        }
        let timestamp = now()
        if !isCompletion, let lastAnnouncedAt, timestamp - lastAnnouncedAt < minimumInterval {
            return false
        }
        lastMessage = trimmed
        lastAnnouncedAt = timestamp
        (overrideAnnouncer ?? announcer).announce(trimmed, element: element)
        return true
    }

    func reset() {
        lastMessage = nil
        lastAnnouncedAt = nil
    }
}

/// Standardized progress spinner wrapper that enforces either an explicit VoiceOver label
/// (standalone mode) or `.accessibilityHidden(true)` (decorative mode beside sibling status text).
struct AccessibleStatusSpinner: View {
    private let label: String?
    let controlSize: ControlSize
    let announces: Bool

    /// Standalone loading spinner with a required non-empty accessibility label (WCAG 2.2 SC 4.1.2).
    init(_ label: String, controlSize: ControlSize = .small, announces: Bool = false) {
        precondition(
            !label.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
            "AccessibleStatusSpinner requires a non-empty accessibility label"
        )
        self.label = label
        self.controlSize = controlSize
        self.announces = announces
    }

    private init(decorativeWithControlSize controlSize: ControlSize) {
        self.label = nil
        self.controlSize = controlSize
        self.announces = false
    }

    /// Decorative spinner hidden from VoiceOver when sibling text already describes the status.
    static func decorative(controlSize: ControlSize = .small) -> AccessibleStatusSpinner {
        AccessibleStatusSpinner(decorativeWithControlSize: controlSize)
    }

    var body: some View {
        if let label {
            ProgressView()
                .controlSize(controlSize)
                .accessibilityLabel(label)
                .liveStatusAnnouncement(announces ? label : nil)
        } else {
            ProgressView()
                .controlSize(controlSize)
                .accessibilityHidden(true)
        }
    }
}

/// Inline loading status row pairing a hidden decorative spinner with visible status text,
/// optional trailing controls (e.g. Cancel/Stop), and debounced VoiceOver announcements
/// via `AccessibilityAnnouncer` (WCAG 2.2 SC 4.1.2 & SC 4.1.3).
struct LiveStatusPresenter<Trailing: View>: View {
    let title: String
    let detail: String?
    let announcement: String?
    let font: Font
    let foregroundStyle: Color?
    let controlSize: ControlSize
    let alignment: VerticalAlignment
    let spacing: CGFloat
    let trailing: Trailing

    init(
        _ title: String,
        detail: String? = nil,
        announcement: String? = nil,
        font: Font = .body,
        foregroundStyle: Color? = nil,
        controlSize: ControlSize = .small,
        alignment: VerticalAlignment? = nil,
        spacing: CGFloat? = nil,
        @ViewBuilder trailing: () -> Trailing
    ) {
        self.title = title
        self.detail = detail
        self.announcement = announcement
        self.font = font
        self.foregroundStyle = foregroundStyle
        self.controlSize = controlSize
        self.alignment = alignment ?? (detail != nil ? .firstTextBaseline : .center)
        self.spacing = spacing ?? (detail != nil ? 10 : 8)
        self.trailing = trailing()
    }

    var body: some View {
        if Trailing.self == EmptyView.self {
            statusRow
                .accessibilityElement(children: .combine)
                .liveStatusAnnouncement(announcement ?? title)
        } else {
            statusRow
                .accessibleInteractiveBanner()
                .liveStatusAnnouncement(announcement ?? title)
        }
    }

    private var statusRow: some View {
        HStack(alignment: alignment, spacing: spacing) {
            AccessibleStatusSpinner.decorative(controlSize: controlSize)
            if let detail, !detail.isEmpty {
                VStack(alignment: .leading, spacing: 2) {
                    titleText
                    Text(verbatim: detail)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            } else {
                titleText
            }
            if Trailing.self != EmptyView.self {
                Spacer(minLength: 8)
                trailing
            }
        }
    }

    @ViewBuilder
    private var titleText: some View {
        if let foregroundStyle {
            Text(verbatim: title)
                .font(font)
                .foregroundStyle(foregroundStyle)
                .fixedSize(horizontal: false, vertical: true)
        } else {
            Text(verbatim: title)
                .font(font)
                .fixedSize(horizontal: false, vertical: true)
        }
    }
}

extension LiveStatusPresenter where Trailing == EmptyView {
    init(
        _ title: String,
        detail: String? = nil,
        announcement: String? = nil,
        font: Font = .body,
        foregroundStyle: Color? = nil,
        controlSize: ControlSize = .small,
        alignment: VerticalAlignment? = nil,
        spacing: CGFloat? = nil
    ) {
        self.init(
            title,
            detail: detail,
            announcement: announcement,
            font: font,
            foregroundStyle: foregroundStyle,
            controlSize: controlSize,
            alignment: alignment,
            spacing: spacing,
            trailing: { EmptyView() }
        )
    }
}

private struct LiveStatusAnnouncementModifier: ViewModifier {
    @Environment(\.accessibilityAnnouncer) private var announcer
    @State private var gate: LiveStatusAnnouncementGate
    let message: String?
    let isCompletion: Bool

    init(message: String?, isCompletion: Bool, minimumInterval: TimeInterval) {
        self.message = message
        self.isCompletion = isCompletion
        _gate = State(initialValue: LiveStatusAnnouncementGate(minimumInterval: minimumInterval))
    }

    func body(content: Content) -> some View {
        content
            .onAppear {
                if let message {
                    gate.post(message, isCompletion: isCompletion, using: announcer)
                }
            }
            .onChange(of: message) { _, newValue in
                if let newValue {
                    gate.post(newValue, isCompletion: isCompletion, using: announcer)
                } else {
                    gate.reset()
                }
            }
    }
}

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
                AccessibleStatusSpinner.decorative()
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

    /// Announces non-empty status changes through `AccessibilityAnnouncer` with deduplication
    /// and throttling, without moving keyboard or VoiceOver focus (WCAG 2.2 SC 4.1.3).
    func liveStatusAnnouncement(
        _ message: String?,
        isCompletion: Bool = false,
        minimumInterval: TimeInterval = 0.75
    ) -> some View {
        modifier(LiveStatusAnnouncementModifier(
            message: message,
            isCompletion: isCompletion,
            minimumInterval: minimumInterval
        ))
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
            AdaptiveFormRow(
                labelWidth: labelWidth,
                relativeTo: .caption,
                horizontalAlignment: .center,
                horizontalSpacing: 8,
                verticalSpacing: 4
            ) {
                Text(verbatim: label)
                    .font(.caption)
                    .foregroundStyle(.secondary)
            } content: {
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
        AccessibleIconButton(label, systemImage: systemImage, help: help, action: action)
            .accessibilityValue(isExpanded ? "Expanded" : "Collapsed")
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
