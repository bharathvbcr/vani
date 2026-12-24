import AppKit
import SwiftUI
import VaniApplyKit

/// The progress board. `compact` is the Home card: the mark, the rail, the
/// outcome bar and the four numbers, without the board list.
struct PipelineBoardView: View {
    @Environment(PipelineModel.self) private var pipeline
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric(relativeTo: .body) private var compactTileMinHeight: CGFloat = 52
    @ScaledMetric(relativeTo: .body) private var regularTileMinHeight: CGFloat = 72
    @ScaledMetric(relativeTo: .caption) private var labeledCountMinWidth: CGFloat = 44
    let board: PipelineBoard
    var compact: Bool = false
    /// Stop and Show Log, while this board is standing in for the running banner.
    var showsRunControls: Bool = false

    @State private var problemsOnly: Bool?

    private var problems: Bool { problemsOnly ?? board.problemsDefault }
    private var visibleRows: [PipelineBoard.BoardRow] {
        problems ? board.rows.filter(\.problem) : board.rows
    }

    var body: some View {
        Group {
            if compact {
                boardContent
            } else {
                boardContent.cardStyle(padding: 12)
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityIdentifier(showsRunControls ? "pipeline.running" : "pipeline.board")
    }

    private var boardContent: some View {
        VStack(alignment: .leading, spacing: compact ? 8 : 12) {
            mark
            if board.showsVisuals {
                if !board.steps.isEmpty { rail }
                if !board.stageLine.isEmpty {
                    Text(board.stageLine)
                        .font(compact ? .caption : .callout)
                        .foregroundStyle(.secondary)
                }
                if !compact, board.fraction != nil || !board.placeCaption.isEmpty {
                    fraction
                }
                if !board.segments.isEmpty { outcome }
                if board.showsCounts { tiles }
                if !compact {
                    if let current = board.current { boardLine(current, prominent: true) }
                    if !board.rows.isEmpty || !board.listNote.isEmpty || !board.footer.isEmpty {
                        list
                    }
                    if let ledger = board.ledgerLine {
                        Text(ledger).font(.callout).foregroundStyle(.secondary)
                    }
                    if let note = updatedNote, !note.isEmpty {
                        Text(note).font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var mark: some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: board.mark.symbol)
                .font(compact ? .body : .title3)
                .foregroundStyle(toneColor)
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    Text(board.mark.title).font(compact ? .callout.weight(.semibold) : .headline)
                    if let badge = board.parallelBadge, !badge.isEmpty {
                        Text(badge)
                            .font(.caption2.weight(.medium))
                            .monospacedDigit()
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, 6)
                            .padding(.vertical, 2)
                            .background(.quaternary.opacity(0.6), in: Capsule())
                    }
                }
                if !board.mark.detail.isEmpty {
                    Text(board.mark.detail)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .accessibilityElement(children: .combine)
            Spacer(minLength: 8)
            if showsRunControls { controls }
        }
        .padding(compact ? 8 : 10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(wash, in: RoundedRectangle(cornerRadius: 12))
        .accessibleInteractiveBanner()
    }

    @ViewBuilder private var controls: some View {
        HStack(spacing: 8) {
            if let log = pipeline.lastLog, pipeline.manualRun != nil {
                Button("Show Log") { External.reveal([log]) }
                    .help(DemoMode.shown(log.path))
            }
            if pipeline.manualRun?.isRunning == true {
                Button("Stop", role: .destructive) { pipeline.stopRun() }
                    .help("Cancel this run; what it already wrote to the ledger stays")
            }
        }
        .controlSize(.small)
    }

    private var rail: some View {
        HStack(alignment: .top, spacing: 0) {
            ForEach(board.steps) { step in
                VStack(spacing: 4) {
                    ZStack {
                        if step.spinner {
                            ProgressView()
                                .controlSize(.small)
                                .accessibilityHidden(true)
                        } else {
                            Image(systemName: stepSymbol(step))
                                .foregroundStyle(stepColor(step))
                        }
                    }
                    .frame(width: compact ? 14 : 18, height: compact ? 14 : 18)
                    Text(step.title)
                        .font(compact ? .caption2 : .caption)
                        .fontWeight(step.phase == .current || step.phase == .failed ? .semibold : .regular)
                        .foregroundStyle(step.phase == .later ? .secondary : .primary)
                        .lineLimit(1)
                }
                .frame(maxWidth: .infinity)
                .accessibilityElement(children: .combine)
                .accessibilityLabel(stepAccessibility(step))
            }
        }
    }

    private var fraction: some View {
        VStack(alignment: .leading, spacing: 4) {
            if let fraction = board.fraction {
                ProgressView(value: Double(fraction.done), total: Double(max(fraction.total, 1)))
                    .tint(.accentColor)
                    .accessibilityLabel("Progress")
                    .accessibilityValue(fraction.caption)
            }
            if !board.placeCaption.isEmpty {
                Text(board.placeCaption)
                    .font(.callout)
                    .monospacedDigit()
                    .foregroundStyle(.secondary)
            }
        }
    }

    private var outcome: some View {
        let visibleSegments = board.segments.filter { $0.count > 0 }
        let dividerWidth = Self.segmentDividerWidth
        let cornerRadius: CGFloat = compact ? 3 : 4
        return VStack(alignment: .leading, spacing: 6) {
            GeometryReader { geo in
                let sum = max(visibleSegments.reduce(0) { $0 + $1.count }, 1)
                let totalGap = CGFloat(max(visibleSegments.count - 1, 0)) * dividerWidth
                let availableWidth = max(geo.size.width - totalGap, 0)
                HStack(spacing: dividerWidth) {
                    ForEach(visibleSegments) { segment in
                        Rectangle()
                            .fill(segmentColor(segment.kind))
                            .frame(width: max(availableWidth * CGFloat(segment.count) / CGFloat(sum), 0))
                    }
                }
                .background(Color(nsColor: .windowBackgroundColor))
            }
            .frame(height: compact ? 8 : 12)
            .clipShape(RoundedRectangle(cornerRadius: cornerRadius))
            .overlay {
                if colorSchemeContrast == .increased {
                    RoundedRectangle(cornerRadius: cornerRadius)
                        .strokeBorder(.separator, lineWidth: 1)
                }
            }
            .accessibilityHidden(true)
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 10) { legend }
                VStack(alignment: .leading, spacing: 4) { legend }
            }
        }
        .accessibilityElement(children: .combine)
        .accessibilityLabel(board.segments.map(\.caption).joined(separator: ", "))
    }

    @ViewBuilder private var legend: some View {
        ForEach(board.segments) { segment in
            HStack(spacing: 4) {
                Image(systemName: Self.segmentSymbol(segment.kind))
                    .font(.caption2.weight(.semibold))
                    .foregroundStyle(segmentColor(segment.kind))
                    .accessibilityHidden(true)
                Text(segment.caption)
                    .font(.caption2)
                    .foregroundStyle(colorSchemeContrast == .increased ? .primary : .secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private var tiles: some View {
        AdaptiveMetricGrid(minItemWidth: compact ? 105 : 135, maxColumns: 4, spacing: compact ? 6 : 8) {
            ForEach(board.counts) { count in
                VStack(alignment: .leading, spacing: compact ? 2 : 4) {
                    tileHeader(for: count)
                    countValue(count.value, large: true)
                }
                .padding(compact ? 6 : 10)
                .frame(
                    maxWidth: .infinity,
                    minHeight: compact ? compactTileMinHeight : regularTileMinHeight,
                    maxHeight: .infinity,
                    alignment: .topLeading
                )
                .background(.quaternary.opacity(0.45), in: RoundedRectangle(cornerRadius: 12))
                .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(.separator))
                .accessibilityElement(children: .combine)
            }
        }
    }

    @ViewBuilder private func tileHeader(for count: PipelineBoard.Count) -> some View {
        if dynamicTypeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 2) {
                Image(systemName: count.symbol)
                    .foregroundStyle(countColor(count.id))
                    .font(compact ? .caption2 : .caption)
                Text(count.title)
                    .font(compact ? .caption2 : .caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } else {
            HStack(spacing: 4) {
                Image(systemName: count.symbol)
                    .foregroundStyle(countColor(count.id))
                    .font(compact ? .caption2 : .caption)
                Text(count.title)
                    .font(compact ? .caption2 : .caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.85)
            }
        }
    }

    private var list: some View {
        VStack(alignment: .leading, spacing: 8) {
            if !board.rows.isEmpty {
                WrapLayout(spacing: 8) {
                    AccessibleSelectionChip("All", isSelected: !problems) { problemsOnly = false }
                    AccessibleSelectionChip("Problems", isSelected: problems) { problemsOnly = true }
                }
                .demoToggle("pipeline.board.problems_only", Binding(get: { problems }, set: { problemsOnly = $0 }))
                if visibleRows.isEmpty {
                    Text("No boards in this filter.")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                } else {
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(visibleRows) { row in
                            boardLine(row, prominent: false)
                            if row.id != visibleRows.last?.id { Divider() }
                        }
                    }
                }
            }
            if !board.listNote.isEmpty {
                Text(board.listNote).font(.callout).foregroundStyle(.secondary)
            }
            if !board.footer.isEmpty {
                Text(board.footer).font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    private func boardLine(_ row: PipelineBoard.BoardRow, prominent: Bool) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Image(systemName: row.symbol)
                .foregroundStyle(row.problem ? Color.problem : Color.secondary)
                .frame(width: 16)
            VStack(alignment: .leading, spacing: 2) {
                Text(row.title).fontWeight(prominent ? .semibold : .medium).lineLimit(1)
                if !row.token.isEmpty {
                    Text(row.token).font(.caption.monospaced()).foregroundStyle(.secondary).lineLimit(1)
                }
                if !row.note.isEmpty {
                    Text(row.note).font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer(minLength: 8)
            if !prominent {
                labeledCount("listed", row.listed)
                labeledCount("added", row.added)
            }
        }
        .padding(.vertical, 4)
        .accessibilityElement(children: .combine)
    }

    private func labeledCount(_ label: String, _ value: PipelineBoard.CountValue) -> some View {
        VStack(alignment: .trailing, spacing: 0) {
            Text(label).font(.caption2).foregroundStyle(.secondary)
            countValue(value, large: false)
        }
        .frame(minWidth: labeledCountMinWidth, alignment: .trailing)
    }

    @ViewBuilder private func countValue(_ value: PipelineBoard.CountValue, large: Bool) -> some View {
        switch value {
        case let .number(n):
            Text(HomeOverview.count(n))
                .metricValueStyle(large ? (compact ? .compact : .prominent) : .inline)
        case .unavailable:
            Label("Not reported", systemImage: "questionmark.circle")
                .font(large ? (compact ? .caption2 : .caption) : .caption2)
                .foregroundStyle(.warning)
                .labelStyle(.titleAndIcon)
                .lineLimit(dynamicTypeSize.isAccessibilitySize ? 2 : 1)
                .minimumScaleFactor(0.75)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private var updatedNote: String? {
        guard let at = board.updatedAt else { return nil }
        return PipelineStatus.LastRun.Progress(ok: true, updatedAt: at).updatedText(at: Date())
    }

    private var markTone: SemanticTone {
        switch board.mark.tone {
        case .running: .accent
        case .succeeded: .healthy
        case .cancelled: .warning
        case .failed: .problem
        }
    }

    private var toneColor: Color {
        markTone.foreground
    }

    private var wash: Color {
        markTone.surfaceFill
    }

    private func stepSymbol(_ step: PipelineBoard.Step) -> String {
        switch step.phase {
        case .done: "checkmark.circle.fill"
        case .current: "circle.fill"
        case .later: "circle"
        case .failed: "xmark.circle.fill"
        }
    }

    private func stepColor(_ step: PipelineBoard.Step) -> Color {
        switch step.phase {
        case .done: SemanticTone.healthy.foreground
        case .current: SemanticTone.accent.foreground
        case .later: Color.secondary
        case .failed: SemanticTone.problem.foreground
        }
    }

    private func stepAccessibility(_ step: PipelineBoard.Step) -> String {
        switch step.phase {
        case .done: "\(step.title), done"
        case .current: "\(step.title), current"
        case .later: "\(step.title), not yet"
        case .failed: "\(step.title), failed"
        }
    }

    static let segmentDividerWidth: CGFloat = 2

    static func segmentSymbol(_ kind: PipelineBoard.Segment.Kind) -> String {
        switch kind {
        case .scraped: "checkmark.circle.fill"
        case .broken: "xmark.circle.fill"
        case .limited: "exclamationmark.triangle.fill"
        case .skipped: "forward.fill"
        case .left: "clock.fill"
        }
    }

    private func segmentColor(_ kind: PipelineBoard.Segment.Kind) -> Color {
        switch kind {
        case .scraped: SemanticTone.accent.foreground
        case .broken: SemanticTone.problem.foreground
        case .limited: SemanticTone.warning.foreground
        case .skipped: Color.secondary
        case .left: SemanticTone.info.foreground
        }
    }

    private func countColor(_ id: String) -> Color {
        switch id {
        case "scraped": SemanticTone.accent.foreground
        case "left": SemanticTone.accent.foreground
        case "listed": SemanticTone.info.foreground
        case "added": SemanticTone.healthy.foreground
        default: Color.secondary
        }
    }
}
