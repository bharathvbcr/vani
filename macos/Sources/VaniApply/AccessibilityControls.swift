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

/// Inline status notice, save state, or async completion message that automatically
/// posts VoiceOver announcements through `AccessibilityAnnouncer` on appear and message
/// change without moving keyboard focus (WCAG 2.2 SC 4.1.3).
struct AccessibleStatusMessage: View {
    @Environment(\.accessibilityAnnouncer) private var environmentAnnouncer

    let message: String
    let announcement: String?
    let systemImage: String?
    let font: Font
    let tint: Color
    let selectable: Bool
    let announce: Bool
    let announcer: AccessibilityAnnouncer?

    init(
        _ message: String,
        announcement: String? = nil,
        systemImage: String? = nil,
        font: Font = .caption,
        tint: Color = .secondary,
        selectable: Bool = false,
        announce: Bool = true,
        announcer: AccessibilityAnnouncer? = nil
    ) {
        self.message = message
        self.announcement = announcement
        self.systemImage = systemImage
        self.font = font
        self.tint = tint
        self.selectable = selectable
        self.announce = announce
        self.announcer = announcer
    }

    private var currentAnnouncement: String {
        (announcement ?? message).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    var body: some View {
        content
            .font(font)
            .foregroundStyle(tint)
            .fixedSize(horizontal: false, vertical: true)
            .onAppear {
                guard announce else { return }
                (announcer ?? environmentAnnouncer).announce(currentAnnouncement)
            }
            .onChange(of: currentAnnouncement) { _, newAnnouncement in
                guard announce else { return }
                (announcer ?? environmentAnnouncer).announce(newAnnouncement)
            }
    }

    @ViewBuilder
    private var content: some View {
        if let systemImage {
            if selectable {
                Label {
                    Text(verbatim: message).textSelection(.enabled)
                } icon: {
                    Image(systemName: systemImage)
                        .accessibilityHidden(true)
                }
            } else {
                Label {
                    Text(verbatim: message)
                } icon: {
                    Image(systemName: systemImage)
                        .accessibilityHidden(true)
                }
            }
        } else if selectable {
            Text(verbatim: message).textSelection(.enabled)
        } else {
            Text(verbatim: message)
        }
    }
}

/// Byte or entry limit counter that adds a warning icon and explicit error text when
/// exceeded (WCAG 2.2 SC 3.3.1, SC 1.4.1) and announces only transitions into or out of
/// the exceeded state so VoiceOver is not spammed on every keystroke.
struct AccessibleLimitCounter: View {
    @Environment(\.accessibilityAnnouncer) private var environmentAnnouncer

    let count: Int
    let limit: Int
    let unitSingular: String
    let unitPlural: String
    let showUnitInCount: Bool
    let announcer: AccessibilityAnnouncer?

    @State private var wasExceeded: Bool?

    init(
        count: Int,
        limit: Int,
        unitSingular: String,
        unitPlural: String,
        showUnitInCount: Bool = true,
        announcer: AccessibilityAnnouncer? = nil
    ) {
        self.count = count
        self.limit = limit
        self.unitSingular = unitSingular
        self.unitPlural = unitPlural
        self.showUnitInCount = showUnitInCount
        self.announcer = announcer
    }

    var isExceeded: Bool { count > limit }
    var excess: Int { max(0, count - limit) }

    static func countText(
        count: Int,
        limit: Int,
        unitPlural: String,
        showUnitInCount: Bool = true
    ) -> String {
        showUnitInCount ? "\(count) of \(limit) \(unitPlural)" : "\(count) of \(limit)"
    }

    static func overLimitText(
        excess: Int,
        unitSingular: String,
        unitPlural: String
    ) -> String {
        let unit = excess == 1 ? unitSingular : unitPlural
        return "Over limit by \(excess) \(unit)"
    }

    static func transitionAnnouncement(
        wasExceeded: Bool?,
        isExceeded: Bool,
        count: Int,
        limit: Int,
        unitSingular: String,
        unitPlural: String
    ) -> String? {
        switch (wasExceeded, isExceeded) {
        case (nil, true), (false, true):
            return overLimitText(
                excess: max(1, count - limit),
                unitSingular: unitSingular,
                unitPlural: unitPlural
            )
        case (true, false):
            return "Within limit, \(count) of \(limit) \(unitPlural)"
        default:
            return nil
        }
    }

    private var formattedCount: String {
        Self.countText(count: count, limit: limit, unitPlural: unitPlural, showUnitInCount: showUnitInCount)
    }

    private var formattedOverLimit: String? {
        guard isExceeded else { return nil }
        return Self.overLimitText(excess: excess, unitSingular: unitSingular, unitPlural: unitPlural)
    }

    private var accessibilityLabelText: String {
        if let over = formattedOverLimit {
            return "\(count) of \(limit) \(unitPlural), \(over)"
        }
        return "\(count) of \(limit) \(unitPlural)"
    }

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 4) {
            if let over = formattedOverLimit {
                Image(systemName: "exclamationmark.triangle.fill")
                    .foregroundStyle(.red)
                    .accessibilityHidden(true)
                Text(verbatim: "\(formattedCount) · \(over)")
                    .monospacedDigit()
                    .foregroundStyle(.red)
                    .fixedSize(horizontal: false, vertical: true)
            } else {
                Text(verbatim: formattedCount)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
        }
        .font(.caption)
        .accessibilityElement(children: .combine)
        .accessibilityLabel(accessibilityLabelText)
        .onAppear {
            if let announcement = Self.transitionAnnouncement(
                wasExceeded: wasExceeded,
                isExceeded: isExceeded,
                count: count,
                limit: limit,
                unitSingular: unitSingular,
                unitPlural: unitPlural
            ) {
                (announcer ?? environmentAnnouncer).announce(announcement)
            }
            wasExceeded = isExceeded
        }
        .onChange(of: isExceeded) { _, newExceeded in
            let previous = wasExceeded ?? !newExceeded
            if let announcement = Self.transitionAnnouncement(
                wasExceeded: previous,
                isExceeded: newExceeded,
                count: count,
                limit: limit,
                unitSingular: unitSingular,
                unitPlural: unitPlural
            ) {
                (announcer ?? environmentAnnouncer).announce(announcement)
            }
            wasExceeded = newExceeded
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
