import AppKit
import SwiftUI

/// Lays items out in rows, wrapping at the proposed width and vertically centering items within each row.
struct WrapLayout: Layout {
    var spacing: CGFloat = 4
    var rowSpacing: CGFloat? = nil

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let rows = arrange(proposal.width ?? .infinity, subviews)
        let vSpacing = rowSpacing ?? spacing
        let width = rows.map(\.width).max() ?? 0
        let height = rows.map(\.height).reduce(0, +) + vSpacing * CGFloat(max(rows.count - 1, 0))
        return CGSize(width: width, height: height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let vSpacing = rowSpacing ?? spacing
        var y = bounds.minY
        for row in arrange(bounds.width, subviews) {
            var x = bounds.minX
            for item in row.items {
                let dy = (row.height - item.size.height) / 2
                subviews[item.index].place(
                    at: CGPoint(x: x, y: y + dy),
                    proposal: ProposedViewSize(item.size)
                )
                x += item.size.width + spacing
            }
            y += row.height + vSpacing
        }
    }

    private struct PlacedItem {
        let index: Int
        let size: CGSize
    }

    private struct Row {
        var items: [PlacedItem] = []
        var width: CGFloat = 0
        var height: CGFloat = 0
    }

    private func measure(_ subview: LayoutSubview, maxWidth: CGFloat) -> CGSize {
        let natural = subview.sizeThatFits(.unspecified)
        guard maxWidth.isFinite, natural.width > maxWidth else { return natural }
        return subview.sizeThatFits(ProposedViewSize(width: max(maxWidth, 0), height: nil))
    }

    private func arrange(_ maxWidth: CGFloat, _ subviews: Subviews) -> [Row] {
        var rows: [Row] = [Row()]
        for i in subviews.indices {
            let size = measure(subviews[i], maxWidth: maxWidth)
            let needed = rows[rows.count - 1].items.isEmpty ? size.width : rows[rows.count - 1].width + spacing + size.width
            if needed > maxWidth, !rows[rows.count - 1].items.isEmpty {
                rows.append(Row())
            }
            var r = rows[rows.count - 1]
            r.width = r.items.isEmpty ? size.width : r.width + spacing + size.width
            r.height = max(r.height, size.height)
            r.items.append(PlacedItem(index: i, size: size))
            rows[rows.count - 1] = r
        }
        return rows.filter { !$0.items.isEmpty }
    }
}

/// Shared resizable modal sheet chrome with a structured heading header (rendered at `.h1`),
/// vertically scrollable body, and a pinned footer separated by dividers.
struct AdaptiveSheetContainer<HeaderAccessory: View, Content: View, Footer: View>: View {
    let title: String
    let subtitle: String?
    let titleFont: Font
    let subtitleFont: Font
    let minWidth: CGFloat
    let idealWidth: CGFloat
    let minHeight: CGFloat
    let idealHeight: CGFloat
    let contentPadding: EdgeInsets
    let scrollsBody: Bool
    let headerAccessory: HeaderAccessory
    let content: Content
    let footer: Footer

    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        @ViewBuilder headerAccessory: () -> HeaderAccessory,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footer: () -> Footer
    ) {
        self.title = title
        self.subtitle = subtitle
        self.titleFont = titleFont
        self.subtitleFont = subtitleFont
        self.minWidth = minWidth
        self.idealWidth = idealWidth
        self.minHeight = minHeight
        self.idealHeight = idealHeight
        self.contentPadding = contentPadding
        self.scrollsBody = scrollsBody
        self.headerAccessory = headerAccessory()
        self.content = content()
        self.footer = footer()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(alignment: .leading, spacing: 6) {
                Text(verbatim: title)
                    .font(titleFont)
                    .accessibleHeading(.h1)
                if let subtitle, !subtitle.isEmpty {
                    Text(verbatim: subtitle)
                        .font(subtitleFont)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                headerAccessory
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 20)
            .padding(.top, 16)
            .padding(.bottom, 12)

            Divider()

            if scrollsBody {
                ScrollView {
                    VStack(alignment: .leading, spacing: 12) {
                        content
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(contentPadding)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                content
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }

            Divider()

            VStack(alignment: .leading, spacing: 8) {
                footer
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
            .background(.background)
        }
        .frame(minWidth: minWidth, idealWidth: idealWidth, minHeight: minHeight, idealHeight: idealHeight)
    }
}

extension AdaptiveSheetContainer where HeaderAccessory == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footer: () -> Footer
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            headerAccessory: { EmptyView() },
            content: content,
            footer: footer
        )
    }
}

/// Pure column-stepping layout backing `AdaptiveMetricGrid`. Equalizes row heights and
/// steps 4-column grids cleanly down `4 -> 2 -> 1` so tiles never compress or leave
/// an orphan tile on a second row.
struct AdaptiveGridLayout: Layout {
    var minItemWidth: CGFloat = 140
    var maxColumns: Int = 4
    var spacing: CGFloat = 12
    var rowSpacing: CGFloat = 12
    var isAccessibilitySize: Bool = false

    /// Returns true when an analytics card deck should render in `AdaptiveMetricGrid`
    /// instead of a horizontal strip: either explicitly requested or automatically
    /// promoted at accessibility text sizes so scaled content never clips.
    nonisolated static func usesGridLayout(
        requestedGrid: Bool,
        dynamicTypeSize: DynamicTypeSize
    ) -> Bool {
        requestedGrid || dynamicTypeSize.isAccessibilitySize
    }

    static func columnCount(
        for availableWidth: CGFloat,
        minItemWidth: CGFloat,
        maxColumns: Int,
        spacing: CGFloat,
        isAccessibilitySize: Bool
    ) -> Int {
        let cap = max(1, isAccessibilitySize ? min(maxColumns, 2) : maxColumns)
        guard availableWidth.isFinite else { return cap }
        guard availableWidth > 0 else { return 1 }
        let itemWidth = max(minItemWidth, 1)
        let gap = max(spacing, 0)
        let fit = max(1, Int(floor((availableWidth + gap) / (itemWidth + gap))))
        let bounded = min(fit, cap)
        if cap == 4, bounded == 3 { return 2 }
        return bounded
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard !subviews.isEmpty else { return .zero }
        let gap = max(spacing, 0)
        let vGap = max(rowSpacing, 0)
        let proposedWidth = proposal.width
        let cols: Int
        let cellWidth: CGFloat
        let totalWidth: CGFloat

        if let proposedWidth, proposedWidth.isFinite, proposedWidth > 0 {
            cols = Self.columnCount(
                for: proposedWidth,
                minItemWidth: minItemWidth,
                maxColumns: maxColumns,
                spacing: gap,
                isAccessibilitySize: isAccessibilitySize
            )
            cellWidth = max((proposedWidth - gap * CGFloat(cols - 1)) / CGFloat(cols), 0)
            totalWidth = proposedWidth
        } else {
            let cap = max(1, isAccessibilitySize ? min(maxColumns, 2) : maxColumns)
            cols = min(cap, subviews.count)
            cellWidth = max(minItemWidth, 1)
            totalWidth = cellWidth * CGFloat(cols) + gap * CGFloat(max(cols - 1, 0))
        }

        let heights = rowHeights(subviews: subviews, columns: cols, cellWidth: cellWidth)
        let totalHeight = heights.reduce(0, +) + vGap * CGFloat(max(heights.count - 1, 0))
        return CGSize(width: totalWidth, height: totalHeight)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        guard !subviews.isEmpty else { return }
        let gap = max(spacing, 0)
        let vGap = max(rowSpacing, 0)
        let cols = Self.columnCount(
            for: bounds.width,
            minItemWidth: minItemWidth,
            maxColumns: maxColumns,
            spacing: gap,
            isAccessibilitySize: isAccessibilitySize
        )
        let cellWidth = max((bounds.width - gap * CGFloat(cols - 1)) / CGFloat(cols), 0)
        let heights = rowHeights(subviews: subviews, columns: cols, cellWidth: cellWidth)

        var y = bounds.minY
        for (rowIndex, rowHeight) in heights.enumerated() {
            let start = rowIndex * cols
            let end = min(start + cols, subviews.count)
            for idx in start ..< end {
                let col = idx - start
                let x = bounds.minX + CGFloat(col) * (cellWidth + gap)
                subviews[idx].place(
                    at: CGPoint(x: x, y: y),
                    proposal: ProposedViewSize(width: cellWidth, height: rowHeight)
                )
            }
            y += rowHeight + vGap
        }
    }

    private func rowHeights(subviews: Subviews, columns: Int, cellWidth: CGFloat) -> [CGFloat] {
        var heights: [CGFloat] = []
        var start = 0
        while start < subviews.count {
            let end = min(start + columns, subviews.count)
            var rowHeight: CGFloat = 0
            for idx in start ..< end {
                let size = subviews[idx].sizeThatFits(ProposedViewSize(width: cellWidth, height: nil))
                rowHeight = max(rowHeight, size.height)
            }
            heights.append(rowHeight)
            start = end
        }
        return heights
    }
}

/// Shared responsive grid for metric tiles and chart cards. Scales `minItemWidth` with
/// Dynamic Type and steps down column count on narrow windows or accessibility text sizes.
struct AdaptiveMetricGrid<Content: View>: View {
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric private var minItemWidth: CGFloat
    let maxColumns: Int
    let spacing: CGFloat
    let rowSpacing: CGFloat
    let content: Content

    init(
        minItemWidth: CGFloat = 140,
        maxColumns: Int = 4,
        spacing: CGFloat = 12,
        rowSpacing: CGFloat? = nil,
        @ViewBuilder content: () -> Content
    ) {
        _minItemWidth = ScaledMetric(wrappedValue: minItemWidth, relativeTo: .body)
        self.maxColumns = maxColumns
        self.spacing = spacing
        self.rowSpacing = rowSpacing ?? spacing
        self.content = content()
    }

    var body: some View {
        AdaptiveGridLayout(
            minItemWidth: minItemWidth,
            maxColumns: maxColumns,
            spacing: spacing,
            rowSpacing: rowSpacing,
            isAccessibilitySize: dynamicTypeSize.isAccessibilitySize
        ) {
            content
        }
    }
}

/// Shared analytics card container built on `AccessibleSectionCard` (card chrome and an `.h3` heading), adding `@ScaledMetric`
/// strip dimensions, and automatic promotion to expanded sizing at accessibility text sizes
/// (WCAG 2.2 SC 1.4.4).
struct ScaledAnalyticsCard<HeaderAccessory: View, Content: View>: View {
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric private var scaledStripWidth: CGFloat
    @ScaledMetric private var scaledStripHeight: CGFloat
    @ScaledMetric private var scaledMinExpandedHeight: CGFloat
    @ScaledMetric private var scaledMaxExpandedHeight: CGFloat

    let title: String
    let help: String
    let expanded: Bool
    let hasMaxExpandedHeight: Bool
    let headerAccessory: HeaderAccessory
    let content: Content

    init(
        _ title: String,
        help: String,
        expanded: Bool = false,
        stripWidth: CGFloat = 260,
        stripHeight: CGFloat = 150,
        minExpandedHeight: CGFloat = 150,
        maxExpandedHeight: CGFloat? = nil,
        @ViewBuilder headerAccessory: () -> HeaderAccessory,
        @ViewBuilder content: () -> Content
    ) {
        self.title = title
        self.help = help
        self.expanded = expanded
        self.hasMaxExpandedHeight = maxExpandedHeight != nil
        _scaledStripWidth = ScaledMetric(wrappedValue: stripWidth, relativeTo: .body)
        _scaledStripHeight = ScaledMetric(wrappedValue: stripHeight, relativeTo: .body)
        _scaledMinExpandedHeight = ScaledMetric(wrappedValue: minExpandedHeight, relativeTo: .body)
        _scaledMaxExpandedHeight = ScaledMetric(wrappedValue: maxExpandedHeight ?? 0, relativeTo: .body)
        self.headerAccessory = headerAccessory()
        self.content = content()
    }

    var body: some View {
        let isExpanded = AdaptiveGridLayout.usesGridLayout(requestedGrid: expanded, dynamicTypeSize: dynamicTypeSize)
        // The card chrome and its .h3 heading come from AccessibleSectionCard, the one titled-card
        // primitive, so the Insights cards stay on the VoiceOver headings rotor.
        AccessibleSectionCard(
            title,
            headingLevel: .h3,
            style: .card(padding: 8, cornerRadius: 8, spacing: 4, fillsWidth: isExpanded, fillsHeight: isExpanded),
            titleFont: .subheadline.bold(),
            trailing: { headerAccessory }
        ) {
            if isExpanded {
                content
                    .frame(
                        maxWidth: .infinity,
                        minHeight: scaledMinExpandedHeight,
                        maxHeight: hasMaxExpandedHeight && !dynamicTypeSize.isAccessibilitySize ? scaledMaxExpandedHeight : nil,
                        alignment: .topLeading
                    )
            } else {
                content
                    .frame(width: scaledStripWidth, height: scaledStripHeight, alignment: .topLeading)
            }
        }
        .help(help)
    }
}

extension ScaledAnalyticsCard where HeaderAccessory == EmptyView {
    init(
        _ title: String,
        help: String,
        expanded: Bool = false,
        stripWidth: CGFloat = 260,
        stripHeight: CGFloat = 150,
        minExpandedHeight: CGFloat = 150,
        maxExpandedHeight: CGFloat? = nil,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            title,
            help: help,
            expanded: expanded,
            stripWidth: stripWidth,
            stripHeight: stripHeight,
            minExpandedHeight: minExpandedHeight,
            maxExpandedHeight: maxExpandedHeight,
            headerAccessory: { EmptyView() },
            content: content
        )
    }
}

/// Enforced modal sheet wrapper that composes `AdaptiveSheetContainer` and a pinned footer with an
/// Escape-bound dismiss button. Passing `error:` opts the sheet into an inline error slot and a
/// `.sheetErrorScope` on that binding, so AppModel errors raised while the sheet is up land in it; a
/// sheet given no binding installs no scope and leaves those errors to the main window's alert.
struct AdaptiveModalSheet<HeaderAccessory: View, Content: View, FooterLeading: View, PrimaryAction: View>: View {
    @Environment(\.dismiss) private var dismiss
    let title: String
    let subtitle: String?
    let titleFont: Font
    let subtitleFont: Font
    let minWidth: CGFloat
    let idealWidth: CGFloat
    let minHeight: CGFloat
    let idealHeight: CGFloat
    let contentPadding: EdgeInsets
    let scrollsBody: Bool
    let dismissLabel: String
    let dismissRole: ButtonRole?
    let dismissAccessibilityIdentifier: String?
    let onDismiss: (() -> Void)?
    let error: Binding<String?>?
    let headerAccessory: HeaderAccessory
    let content: Content
    let footerLeading: FooterLeading
    let primaryAction: PrimaryAction

    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Cancel",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder headerAccessory: () -> HeaderAccessory,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footerLeading: () -> FooterLeading,
        @ViewBuilder primaryAction: () -> PrimaryAction
    ) {
        self.title = title
        self.subtitle = subtitle
        self.titleFont = titleFont
        self.subtitleFont = subtitleFont
        self.minWidth = minWidth
        self.idealWidth = idealWidth
        self.minHeight = minHeight
        self.idealHeight = idealHeight
        self.contentPadding = contentPadding
        self.scrollsBody = scrollsBody
        self.dismissLabel = dismissLabel
        self.dismissRole = dismissRole
        self.dismissAccessibilityIdentifier = dismissAccessibilityIdentifier
        self.onDismiss = onDismiss
        self.error = error
        self.headerAccessory = headerAccessory()
        self.content = content()
        self.footerLeading = footerLeading()
        self.primaryAction = primaryAction()
    }

    var body: some View {
        AdaptiveSheetContainer(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody
        ) {
            headerAccessory
        } content: {
            if scrollsBody {
                content
                if let error, let message = error.wrappedValue {
                    InlineErrorBanner(message: message) {
                        error.wrappedValue = nil
                    }
                }
            } else {
                VStack(alignment: .leading, spacing: 0) {
                    content
                    if let error, let message = error.wrappedValue {
                        InlineErrorBanner(message: message) {
                            error.wrappedValue = nil
                        }
                        .padding(.horizontal, 20)
                        .padding(.vertical, 10)
                    }
                }
            }
        } footer: {
            HStack(alignment: .center, spacing: 8) {
                footerLeading
                Spacer(minLength: 8)
                dismissButton
                primaryAction
            }
        }
        .modifier(OptionalSheetErrorScope(error: error))
    }

    @ViewBuilder
    private var dismissButton: some View {
        let button = Button(dismissLabel, role: dismissRole) {
            if let onDismiss {
                onDismiss()
            } else {
                dismiss()
            }
        }
        .keyboardShortcut(.cancelAction)

        if let dismissAccessibilityIdentifier {
            button.accessibilityIdentifier(dismissAccessibilityIdentifier)
        } else {
            button
        }
    }
}

/// Installs `SheetErrorScope` only when the sheet passed an error binding.
private struct OptionalSheetErrorScope: ViewModifier {
    let error: Binding<String?>?

    func body(content: Content) -> some View {
        if let error {
            content.sheetErrorScope(error)
        } else {
            content
        }
    }
}

extension AdaptiveModalSheet where FooterLeading == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Cancel",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder headerAccessory: () -> HeaderAccessory,
        @ViewBuilder content: () -> Content,
        @ViewBuilder primaryAction: () -> PrimaryAction
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: headerAccessory,
            content: content,
            footerLeading: { EmptyView() },
            primaryAction: primaryAction
        )
    }
}

extension AdaptiveModalSheet where PrimaryAction == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Done",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder headerAccessory: () -> HeaderAccessory,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footerLeading: () -> FooterLeading
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: headerAccessory,
            content: content,
            footerLeading: footerLeading,
            primaryAction: { EmptyView() }
        )
    }
}

extension AdaptiveModalSheet where FooterLeading == EmptyView, PrimaryAction == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Done",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder headerAccessory: () -> HeaderAccessory,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: headerAccessory,
            content: content,
            footerLeading: { EmptyView() },
            primaryAction: { EmptyView() }
        )
    }
}

extension AdaptiveModalSheet where HeaderAccessory == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Cancel",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footerLeading: () -> FooterLeading,
        @ViewBuilder primaryAction: () -> PrimaryAction
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: { EmptyView() },
            content: content,
            footerLeading: footerLeading,
            primaryAction: primaryAction
        )
    }
}

extension AdaptiveModalSheet where HeaderAccessory == EmptyView, FooterLeading == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Cancel",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder content: () -> Content,
        @ViewBuilder primaryAction: () -> PrimaryAction
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: { EmptyView() },
            content: content,
            footerLeading: { EmptyView() },
            primaryAction: primaryAction
        )
    }
}

extension AdaptiveModalSheet where HeaderAccessory == EmptyView, PrimaryAction == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Done",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footerLeading: () -> FooterLeading
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: { EmptyView() },
            content: content,
            footerLeading: footerLeading,
            primaryAction: { EmptyView() }
        )
    }
}

extension AdaptiveModalSheet where HeaderAccessory == EmptyView, FooterLeading == EmptyView, PrimaryAction == EmptyView {
    init(
        title: String,
        subtitle: String? = nil,
        titleFont: Font = .headline,
        subtitleFont: Font = .callout,
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Done",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            title: title,
            subtitle: subtitle,
            titleFont: titleFont,
            subtitleFont: subtitleFont,
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            headerAccessory: { EmptyView() },
            content: content,
            footerLeading: { EmptyView() },
            primaryAction: { EmptyView() }
        )
    }
}

/// Layout style for `AdaptiveFormRow` at standard (non-accessibility) Dynamic Type sizes.
enum AdaptiveFormRowStyle: Equatable, Sendable {
    /// Horizontal `HStack` pairing the label and control inline.
    case inline
    /// Native macOS `Form` `LabeledContent` row at standard sizes, stacking vertically at accessibility sizes.
    case form
}

/// Shared form row that scales any fixed label column width with `@ScaledMetric` at standard
/// Dynamic Type sizes and automatically reflows to a vertical stack at accessibility text sizes
/// (WCAG 2.2 SC 1.4.4).
struct AdaptiveFormRow<Label: View, Content: View>: View {
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric private var scaledLabelWidth: CGFloat

    let hasLabelWidth: Bool
    let isEmptyLabel: Bool
    let style: AdaptiveFormRowStyle
    let horizontalAlignment: VerticalAlignment
    let horizontalSpacing: CGFloat
    let verticalSpacing: CGFloat
    let label: Label
    let content: Content

    /// Returns true when `AdaptiveFormRow` switches from horizontal columns to a vertical stack.
    nonisolated static func usesVerticalStack(for dynamicTypeSize: DynamicTypeSize) -> Bool {
        dynamicTypeSize.isAccessibilitySize
    }

    init(
        labelWidth: CGFloat? = nil,
        relativeTo textStyle: Font.TextStyle = .body,
        isEmptyLabel: Bool = false,
        style: AdaptiveFormRowStyle = .inline,
        horizontalAlignment: VerticalAlignment = .firstTextBaseline,
        horizontalSpacing: CGFloat = 8,
        verticalSpacing: CGFloat = 4,
        @ViewBuilder label: () -> Label,
        @ViewBuilder content: () -> Content
    ) {
        self.hasLabelWidth = labelWidth != nil
        self.isEmptyLabel = isEmptyLabel
        self.style = style
        self.horizontalAlignment = horizontalAlignment
        self.horizontalSpacing = horizontalSpacing
        self.verticalSpacing = verticalSpacing
        _scaledLabelWidth = ScaledMetric(wrappedValue: labelWidth ?? 0, relativeTo: textStyle)
        self.label = label()
        self.content = content()
    }

    var body: some View {
        if Self.usesVerticalStack(for: dynamicTypeSize) {
            VStack(alignment: .leading, spacing: verticalSpacing) {
                if !isEmptyLabel {
                    label
                        .fixedSize(horizontal: false, vertical: true)
                }
                content
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        } else if style == .form, !hasLabelWidth, !isEmptyLabel {
            LabeledContent {
                content
            } label: {
                label
                    .fixedSize(horizontal: false, vertical: true)
            }
        } else {
            HStack(alignment: horizontalAlignment, spacing: horizontalSpacing) {
                if isEmptyLabel {
                    if hasLabelWidth {
                        Color.clear
                            .frame(width: scaledLabelWidth, height: 1)
                            .accessibilityHidden(true)
                    }
                } else if hasLabelWidth {
                    label
                        .frame(width: scaledLabelWidth, alignment: .leading)
                        .fixedSize(horizontal: false, vertical: true)
                } else {
                    label
                        .fixedSize(horizontal: false, vertical: true)
                }
                content
            }
        }
    }
}

extension AdaptiveFormRow where Label == Text {
    init(
        _ title: String,
        labelWidth: CGFloat? = nil,
        relativeTo textStyle: Font.TextStyle = .body,
        style: AdaptiveFormRowStyle = .inline,
        horizontalAlignment: VerticalAlignment = .firstTextBaseline,
        horizontalSpacing: CGFloat = 8,
        verticalSpacing: CGFloat = 4,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            labelWidth: labelWidth,
            relativeTo: textStyle,
            isEmptyLabel: title.isEmpty,
            style: style,
            horizontalAlignment: horizontalAlignment,
            horizontalSpacing: horizontalSpacing,
            verticalSpacing: verticalSpacing,
            label: { Text(verbatim: title) },
            content: content
        )
    }
}

extension AdaptiveFormRow where Label == EmptyView {
    /// Indented continuation row aligned under a `labelWidth` column at standard sizes,
    /// collapsing to leading alignment at accessibility text sizes.
    init(
        indentWidth: CGFloat,
        relativeTo textStyle: Font.TextStyle = .body,
        horizontalAlignment: VerticalAlignment = .firstTextBaseline,
        horizontalSpacing: CGFloat = 8,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            labelWidth: indentWidth,
            relativeTo: textStyle,
            isEmptyLabel: true,
            style: .inline,
            horizontalAlignment: horizontalAlignment,
            horizontalSpacing: horizontalSpacing,
            verticalSpacing: 4,
            label: { EmptyView() },
            content: content
        )
    }
}

/// Shared popover container that scales width and max height with `@ScaledMetric` and clamps
/// dimensions cleanly within visible screen bounds so popovers never clip at accessibility sizes.
struct ScaledPopoverContainer<Content: View>: View {
    struct ClampedDimensions: Equatable, Sendable {
        let width: CGFloat
        let maxHeight: CGFloat?
    }

    @ScaledMetric private var scaledWidth: CGFloat
    @ScaledMetric private var scaledMaxHeight: CGFloat

    let hasMaxHeight: Bool
    let padding: CGFloat
    let content: Content

    /// Clamps scaled popover dimensions to positive, non-overflowing bounds within `visibleFrame`.
    nonisolated static func clampedDimensions(
        scaledWidth: CGFloat,
        scaledMaxHeight: CGFloat?,
        visibleFrame: CGRect?
    ) -> ClampedDimensions {
        let safeScreenWidth: CGFloat
        let safeScreenHeight: CGFloat
        if let frame = visibleFrame, frame.width.isFinite, frame.width > 0, frame.height.isFinite, frame.height > 0 {
            safeScreenWidth = max(240, frame.width - 48)
            safeScreenHeight = max(240, frame.height - 64)
        } else {
            safeScreenWidth = 720
            safeScreenHeight = 760
        }

        let finiteWidth = scaledWidth.isFinite ? scaledWidth : 340
        let width = max(160, min(finiteWidth, safeScreenWidth))

        let clampedMaxHeight: CGFloat?
        if let rawHeight = scaledMaxHeight {
            let finiteHeight = rawHeight.isFinite ? rawHeight : safeScreenHeight
            clampedMaxHeight = max(180, min(finiteHeight, safeScreenHeight))
        } else {
            clampedMaxHeight = nil
        }

        return ClampedDimensions(width: width, maxHeight: clampedMaxHeight)
    }

    init(
        width: CGFloat,
        maxHeight: CGFloat? = nil,
        padding: CGFloat = 14,
        relativeTo textStyle: Font.TextStyle = .body,
        @ViewBuilder content: () -> Content
    ) {
        self.hasMaxHeight = maxHeight != nil
        self.padding = padding
        _scaledWidth = ScaledMetric(wrappedValue: width, relativeTo: textStyle)
        _scaledMaxHeight = ScaledMetric(wrappedValue: maxHeight ?? 0, relativeTo: textStyle)
        self.content = content()
    }

    var body: some View {
        let dimensions = Self.clampedDimensions(
            scaledWidth: scaledWidth,
            scaledMaxHeight: hasMaxHeight ? scaledMaxHeight : nil,
            visibleFrame: NSScreen.main?.visibleFrame
        )
        content
            .padding(padding)
            .frame(width: dimensions.width)
            .frame(maxHeight: dimensions.maxHeight)
    }
}

private struct ScaledFrameModifier: ViewModifier {
    let hasWidth: Bool
    let hasHeight: Bool
    let alignment: Alignment
    @ScaledMetric private var scaledWidth: CGFloat
    @ScaledMetric private var scaledHeight: CGFloat

    init(width: CGFloat?, height: CGFloat?, alignment: Alignment, relativeTo textStyle: Font.TextStyle) {
        self.hasWidth = width != nil
        self.hasHeight = height != nil
        self.alignment = alignment
        _scaledWidth = ScaledMetric(wrappedValue: width ?? 0, relativeTo: textStyle)
        _scaledHeight = ScaledMetric(wrappedValue: height ?? 0, relativeTo: textStyle)
    }

    func body(content: Content) -> some View {
        content.frame(
            width: hasWidth ? scaledWidth : nil,
            height: hasHeight ? scaledHeight : nil,
            alignment: alignment
        )
    }
}

private struct ScaledMaxHeightModifier: ViewModifier {
    let alignment: Alignment
    @ScaledMetric private var scaledMaxHeight: CGFloat

    init(maxHeight: CGFloat, alignment: Alignment, relativeTo textStyle: Font.TextStyle) {
        self.alignment = alignment
        _scaledMaxHeight = ScaledMetric(wrappedValue: maxHeight, relativeTo: textStyle)
    }

    func body(content: Content) -> some View {
        content.frame(maxHeight: scaledMaxHeight, alignment: alignment)
    }
}

extension View {
    /// Applies `@ScaledMetric`-scaled fixed width and/or height so text-bearing inputs and containers
    /// grow proportionally with Dynamic Type (WCAG 2.2 SC 1.4.4).
    func scaledFrame(
        width: CGFloat? = nil,
        height: CGFloat? = nil,
        alignment: Alignment = .center,
        relativeTo textStyle: Font.TextStyle = .body
    ) -> some View {
        modifier(ScaledFrameModifier(width: width, height: height, alignment: alignment, relativeTo: textStyle))
    }

    /// Applies a `@ScaledMetric`-scaled `maxHeight` bound to scrollable regions and popovers.
    func scaledMaxHeight(
        _ maxHeight: CGFloat,
        alignment: Alignment = .center,
        relativeTo textStyle: Font.TextStyle = .body
    ) -> some View {
        modifier(ScaledMaxHeightModifier(maxHeight: maxHeight, alignment: alignment, relativeTo: textStyle))
    }
}
