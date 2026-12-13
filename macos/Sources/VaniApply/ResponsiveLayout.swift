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

/// Shared resizable modal sheet chrome with a fixed header, vertically scrollable body,
/// and a pinned footer separated by dividers.
struct AdaptiveSheetContainer<Header: View, Content: View, Footer: View>: View {
    let minWidth: CGFloat
    let idealWidth: CGFloat
    let minHeight: CGFloat
    let idealHeight: CGFloat
    let contentPadding: EdgeInsets
    let scrollsBody: Bool
    let header: Header
    let content: Content
    let footer: Footer

    init(
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        @ViewBuilder header: () -> Header,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footer: () -> Footer
    ) {
        self.minWidth = minWidth
        self.idealWidth = idealWidth
        self.minHeight = minHeight
        self.idealHeight = idealHeight
        self.contentPadding = contentPadding
        self.scrollsBody = scrollsBody
        self.header = header()
        self.content = content()
        self.footer = footer()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(alignment: .leading, spacing: 6) {
                header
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

/// Pure column-stepping layout backing `AdaptiveMetricGrid`. Equalizes row heights and
/// steps 4-column grids cleanly down `4 -> 2 -> 1` so tiles never compress or leave
/// an orphan tile on a second row.
struct AdaptiveGridLayout: Layout {
    var minItemWidth: CGFloat = 140
    var maxColumns: Int = 4
    var spacing: CGFloat = 12
    var rowSpacing: CGFloat = 12
    var isAccessibilitySize: Bool = false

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

