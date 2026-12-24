import Charts
import SwiftUI
import VaniApplyKit

/// Presentation mode for `InsightsPanel`: a compact horizontal ribbon (`strip`)
/// or an expanded adaptive multi-row grid (`grid`).
enum InsightsLayoutMode: String, CaseIterable, Identifiable {
    case strip
    case grid

    var id: String { rawValue }

    var title: String {
        switch self {
        case .strip: "Strip"
        case .grid: "Grid"
        }
    }
}

/// Presentation mode for the `Relevance × age` card: scatter plot (`chart`) or
/// keyboard-navigable data table (`table`).
enum ScatterPresentationMode: String, CaseIterable, Identifiable {
    case chart
    case table

    var id: String { rawValue }

    var title: String {
        switch self {
        case .chart: "Chart"
        case .table: "Table"
        }
    }
}

/// Charts over the jobs the list currently selects (view, search and
/// filters): where relevance and freshness fall, how triage read the roles,
/// which skills they ask for and who is hiring. The scores are Vani's
/// display-only ones (`vani jobs`); nothing here changes what the engine keeps.
struct InsightsPanel: View {
    @Environment(JobsModel.self) private var jobs
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    /// Maximum height of the expanded grid's scroll region, supplied by `JobsView`
    /// relative to the window height so `JobList` and `JobDetail` stay visible.
    var maxExpandedHeight: CGFloat? = nil
    @State private var layoutMode: InsightsLayoutMode = .strip
    @State private var scatterMode: ScatterPresentationMode = .chart

    private var usesGridLayout: Bool {
        AdaptiveGridLayout.usesGridLayout(requestedGrid: layoutMode == .grid, dynamicTypeSize: dynamicTypeSize)
    }

    private var resolvedMaxExpandedHeight: CGFloat {
        maxExpandedHeight ?? 360
    }

    var body: some View {
        if jobs.view.isRanked {
            charts
        } else {
            // Vani refuses stats of postings no run has triaged (no fit or score to chart).
            Label("These charts show fit, relevance and priority, which postings awaiting triage do not have yet. Open another view to chart ranked roles.",
                  systemImage: "hourglass")
                .font(.callout)
                .foregroundStyle(.secondary)
                .padding(.horizontal, 12)
                .padding(.vertical, 8)
        }
    }

    private var charts: some View {
        VStack(alignment: .leading, spacing: 8) {
            summary
            if let stats = jobs.stats {
                if usesGridLayout {
                    ScrollView(.vertical) {
                        AdaptiveMetricGrid(minItemWidth: 320, maxColumns: 3, spacing: 12) {
                            cardsContent(stats: stats)
                        }
                        .padding(.bottom, 6)
                    }
                    .frame(maxHeight: resolvedMaxExpandedHeight)
                    .scrollIndicators(.visible)
                    .demoRegion("jobs.insights.charts")
                } else {
                    ScrollView(.horizontal) {
                        HStack(alignment: .top, spacing: 12) {
                            cardsContent(stats: stats)
                        }
                        .padding(.bottom, 6)
                    }
                    .scrollIndicators(.visible)
                    .demoRegion("jobs.insights.charts")
                }
            } else if let err = jobs.statsError {
                Label {
                    Text(verbatim: err)
                } icon: {
                    Image(systemName: "exclamationmark.triangle")
                }
                .foregroundStyle(.secondary)
            } else {
                AccessibleSpinner("Loading insights").frame(maxWidth: .infinity, minHeight: 120)
            }
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }

    @ViewBuilder
    private func cardsContent(stats: JobsStats) -> some View {
        let scrollsBars = !usesGridLayout
        ScaledAnalyticsCard(
            "Relevance × age",
            help: "Each dot is a role in the list: up is more relevant, left is newer. Triangles are dated by when Vani first saw them; the board gave no date. Click a dot or switch to Table mode to inspect and open roles.",
            expanded: usesGridLayout,
            minExpandedHeight: 185
        ) {
            Picker("Relevance × age presentation", selection: $scatterMode) {
                ForEach(ScatterPresentationMode.allCases) { mode in
                    Text(mode.title).tag(mode)
                }
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            .controlSize(.small)
            .fixedSize()
            .accessibilityLabel("Relevance × age presentation")
            .accessibilityIdentifier("insights.scatter.presentation")
            .help(scatterMode == .chart ? "Switch to accessible data table" : "Switch to scatter chart")
        } content: {
            RelevanceScatter(presentation: scatterMode)
        }
        .demoChoice("jobs.insights.scatter.mode", $scatterMode)
        .demoAnchor("jobs.insights.scatter")
        card("Role fit", help: "How triage read each role against your target roles. Click a bar to filter by it.") {
            FitBars(stats: stats, scrollsVertically: scrollsBars)
        }
        .demoAnchor("jobs.insights.fit")
        SkillsToBuildCard(expanded: usesGridLayout).demoAnchor("jobs.insights.skills")
        card("Age", help: "How long ago roles were posted. The lighter part is dated by first sight, an upper bound on age.", minExpandedHeight: 185) {
            AgeBars(stats: stats)
        }
        .demoAnchor("jobs.insights.age")
        card("Top keywords", help: "Skills and tools the most roles mention, without each company's standard blurb. Rows marked with a Target badge are named in your target summary.") {
            KeywordBars(stats: stats, scrollsVertically: scrollsBars)
        }
        .demoAnchor("jobs.insights.keywords")
        card("Companies", help: "Roles per company, with each row's total count and strong-fit count shown beside the bar.") {
            CompanyBars(stats: stats, scrollsVertically: scrollsBars)
        }
        .demoAnchor("jobs.insights.companies")
        if let pay = stats.salary {
            card("Pay (\(pay.currency))", help: "Roles by the middle of the yearly pay their posting states, in the filter's currency. Roles stating no pay, or pay only in another currency, are counted below, not charted.", minExpandedHeight: 185) {
                PayBars(salary: pay)
            }
            .demoAnchor("jobs.insights.pay")
        }
        if stats.state != nil {
            card("Where", help: "Roles the board lists as remote, then roles per US state, as the board's location names them (not triage's work-mode reading). Click a bar to filter by it.") {
                WhereBars(stats: stats, scrollsVertically: scrollsBars)
            }
            .demoAnchor("jobs.insights.places")
        }
    }

    @ViewBuilder
    private var summary: some View {
        HStack(spacing: 8) {
            if let s = jobs.stats {
                let basis = basisText(s)
                Text("\(s.total) \(s.total == 1 ? "role" : "roles")").font(.headline)
                    .accessibleHeading(.h2)
                Text(verbatim: basis)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .truncationMode(.tail)
                    .help(basis)
                if let w = s.insight?.warning {
                    Label {
                        Text(verbatim: w)
                    } icon: {
                        Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.warning)
                    }
                    .lineLimit(1)
                    .help(w)
                }
            }
            Spacer(minLength: 8)
            Picker("Insights layout", selection: $layoutMode) {
                ForEach(InsightsLayoutMode.allCases) { mode in
                    Text(mode.title).tag(mode)
                }
            }
            .pickerStyle(.segmented)
            .labelsHidden()
            .controlSize(.small)
            .fixedSize()
            .accessibilityLabel("Insights layout")
            .accessibilityIdentifier("insights.layout")
            .demoChoice("jobs.insights.layout", $layoutMode)
            .help(layoutMode == .strip ? "Switch to expanded grid to view all chart rows" : "Switch to compact horizontal strip")
            if !jobs.filter.isEmpty {
                Button("Clear Filters") { jobs.clearFilter() }
                    .controlSize(.small)
            }
        }
        .font(.callout)
    }

    /// Says what relevance rests on, so a sparse rank is not mistaken for a
    /// low one.
    private func basisText(_ s: JobsStats) -> String {
        let rank = s.basis["rank"] ?? 0, fit = s.basis["fit"] ?? 0, none = s.basis["none"] ?? 0
        var parts: [String] = []
        if rank > 0 { parts.append("\(rank) by DevPrism rank") }
        if fit > 0 { parts.append("\(fit) by triage fit") }
        if none > 0 { parts.append("\(none) unread") }
        let dated = s.freshSource["posted"] ?? 0, seen = s.freshSource["seen"] ?? 0
        return "relevance: " + parts.joined(separator: ", ") + " · dated by board \(dated), by first sight \(seen)"
    }

    private func card<C: View>(
        _ title: String,
        help: String,
        minExpandedHeight: CGFloat = 150,
        @ViewBuilder content: () -> C
    ) -> some View {
        ScaledAnalyticsCard(
            title,
            help: help,
            expanded: usesGridLayout,
            minExpandedHeight: minExpandedHeight,
            content: content
        )
    }
}

// MARK: - Charts

struct RelevanceScatter: View {
    @Environment(JobsModel.self) private var jobs
    var presentation: ScatterPresentationMode = .chart
    /// Ages past a year are drawn at the edge, and the axis is square-root
    /// scaled, so the recent weeks spread out while months-old roles bunch up.
    static let maxAge = 365

    var body: some View {
        let pts = jobs.pageIndex.scatterPoints
        if pts.isEmpty {
            ContentUnavailableView("No dated roles", systemImage: "circle.dotted")
        } else if presentation == .table {
            RelevanceScatterTable(points: pts)
        } else {
            Chart(pts) { job in
                PointMark(
                    x: .value("Age (days)", min(job.ageDays ?? 0, Self.maxAge)),
                    y: .value("Relevance", job.relevance ?? 0)
                )
                .foregroundStyle(by: .value("Fit", Job.label(for: job.triage?["role_fit"] ?? "none")))
                .symbol(job.freshSource == .seen ? .triangle : .circle)
                .symbolSize(28)
                .opacity(0.8)
            }
            .chartForegroundStyleScale(domain: fitDomain, range: fitDomain.map { fitColor(label: $0) })
            .chartLegend(position: .bottom, alignment: .leading, spacing: 4)
            .chartXScale(domain: 0 ... Self.maxAge, type: .squareRoot)
            .chartXAxis { AxisMarks(values: [0, 7, 30, 90, 180, 365]) }
            .chartYScale(domain: 0 ... 100)
            .chartXAxisLabel("days old")
            .chartYAxisLabel("relevance")
            .chartOverlay { proxy in
                RelevanceScatterOverlay(proxy: proxy, points: pts)
            }
            .accessibilityLabel("Relevance against age for \(pts.count) roles")
        }
    }

    private var fitDomain: [String] { (Job.roleFitOrder + ["none"]).map { Job.label(for: $0) } }

    /// VoiceOver description of a scatter point or table row, always including role fit,
    /// relevance, age, and date source.
    nonisolated static func pointAccessibilityLabel(_ job: Job) -> String {
        var parts = [job.title, job.company]
        let fitLabel = Job.label(for: job.triage?["role_fit"] ?? "none")
        parts.append("fit \(fitLabel)")
        if let r = job.relevance, r.isFinite {
            parts.append("relevance \(Int(min(max(r, 0), 100).rounded()))")
        }
        if let age = job.ageDays {
            parts.append(age == 0 ? "today" : "\(age) \(age == 1 ? "day" : "days") old")
        }
        parts.append(job.freshSource == .seen ? "dated by first sight" : "dated by board")
        return parts.joined(separator: ", ")
    }
}

/// Synchronized, keyboard-navigable table alternative for `RelevanceScatter` with 24pt
/// selectable rows displaying title, fit tier, relevance, age, and date source.
private struct RelevanceScatterTable: View {
    @Environment(JobsModel.self) private var jobs
    let points: [Job]

    var body: some View {
        ScrollView(.vertical) {
            VStack(alignment: .leading, spacing: 4) {
                ForEach(points, id: \.key) { job in
                    let isSelected = jobs.selection == job.key
                    let fitCode = job.triage?["role_fit"] ?? "none"
                    let fitLabel = Job.label(for: fitCode)
                    let relevanceText: String = {
                        guard let r = job.relevance, r.isFinite else { return "—" }
                        return "\(Int(min(max(r, 0), 100).rounded()))"
                    }()
                    let ageText: String = {
                        guard let age = job.ageDays else { return "—" }
                        return age == 0 ? "today" : "\(age)d"
                    }()
                    let isSeen = job.freshSource == .seen

                    Button {
                        jobs.selection = job.key
                    } label: {
                        HStack(spacing: 6) {
                            if isSelected {
                                Image(systemName: "checkmark")
                                    .font(.caption2.weight(.bold))
                                    .foregroundStyle(Color.accentColor)
                                    .accessibilityHidden(true)
                            }
                            VStack(alignment: .leading, spacing: 1) {
                                Text(verbatim: job.title)
                                    .font(isSelected ? .caption.bold() : .caption)
                                    .lineLimit(1)
                                    .truncationMode(.tail)
                                HStack(spacing: 6) {
                                    Text(verbatim: fitLabel)
                                        .font(.caption2.weight(.semibold))
                                        .padding(.horizontal, 4)
                                        .padding(.vertical, 1)
                                        .background(
                                            fitColor(code: fitCode).opacity(0.15),
                                            in: Capsule()
                                        )
                                        .overlay(
                                            Capsule()
                                                .strokeBorder(fitColor(code: fitCode).opacity(0.6), lineWidth: 0.75)
                                        )
                                    Text(verbatim: "Rel \(relevanceText)")
                                        .font(.caption2.monospacedDigit())
                                        .foregroundStyle(.secondary)
                                    Text(verbatim: ageText)
                                        .font(.caption2.monospacedDigit())
                                        .foregroundStyle(.secondary)
                                    Label(
                                        isSeen ? "First seen" : "Board date",
                                        systemImage: isSeen ? "triangle.fill" : "circle.fill"
                                    )
                                    .font(.caption2)
                                    .foregroundStyle(.secondary)
                                    .lineLimit(1)
                                }
                            }
                            Spacer(minLength: 0)
                        }
                        .padding(.horizontal, 6)
                        .padding(.vertical, 3)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(
                            isSelected ? Color.accentColor.opacity(0.1) : Color.clear,
                            in: RoundedRectangle(cornerRadius: 4)
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: 4)
                                .strokeBorder(isSelected ? Color.accentColor : Color.secondary.opacity(0.2), lineWidth: 1)
                        )
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibleHitTarget(minWidth: 24, minHeight: 24)
                    .accessibilityLabel(RelevanceScatter.pointAccessibilityLabel(job))
                    .accessibilitySelectable(isSelected)
                    .accessibilityIdentifier("insights.scatter.row.\(job.key)")
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.trailing, 2)
        }
        .scrollIndicators(.visible)
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Relevance against age table for \(points.count) roles")
    }
}

/// Renders the selected-role highlight and handles tap hit-testing apart from the
/// static `Chart`, so selection changes do not rebuild every `PointMark`.
private struct RelevanceScatterOverlay: View {
    @Environment(JobsModel.self) private var jobs
    @FocusState private var isFocused: Bool
    let proxy: ChartProxy
    let points: [Job]

    var body: some View {
        GeometryReader { geo in
            ZStack {
                Rectangle()
                    .fill(.clear)
                    .contentShape(Rectangle())
                    .onTapGesture { loc in select(at: loc, geo: geo) }
                    .focusable(!points.isEmpty)
                    .focused($isFocused)
                    .accessibleFocusRing(isFocused: isFocused, cornerRadius: 6)
                    .onKeyPress(.leftArrow) { stepSelection(by: -1); return .handled }
                    .onKeyPress(.rightArrow) { stepSelection(by: 1); return .handled }
                    .onKeyPress(.upArrow) { stepSelection(by: -1); return .handled }
                    .onKeyPress(.downArrow) { stepSelection(by: 1); return .handled }
                    .onKeyPress(.return) { ensureSelection(); return .handled }
                    .onKeyPress(.space) { ensureSelection(); return .handled }
                    .accessibilityRepresentation {
                        VStack {
                            ForEach(points, id: \.key) { point in
                                Button(RelevanceScatter.pointAccessibilityLabel(point)) {
                                    jobs.selection = point.key
                                }
                                .accessibilitySelectable(jobs.selection == point.key)
                            }
                        }
                    }
                if let key = jobs.selection,
                   let selected = jobs.pageIndex.byKey[key],
                   let age = selected.ageDays,
                   let relevance = selected.relevance,
                   let plot = proxy.plotFrame,
                   let x = proxy.position(forX: min(age, RelevanceScatter.maxAge)),
                   let y = proxy.position(forY: relevance) {
                    let origin = geo[plot].origin
                    let color = fitColor(code: selected.triage?["role_fit"] ?? "none")
                    highlightMarker(seen: selected.freshSource == .seen, color: color)
                        .position(x: x + origin.x, y: y + origin.y)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
            }
        }
    }

    private func stepSelection(by delta: Int) {
        guard !points.isEmpty else { return }
        if let current = jobs.selection, let idx = points.firstIndex(where: { $0.key == current }) {
            let next = (idx + delta + points.count) % points.count
            jobs.selection = points[next].key
        } else {
            jobs.selection = delta >= 0 ? points.first?.key : points.last?.key
        }
    }

    private func ensureSelection() {
        guard jobs.selection == nil, let first = points.first else { return }
        jobs.selection = first.key
    }

    @ViewBuilder
    private func highlightMarker(seen: Bool, color: Color) -> some View {
        if seen {
            Image(systemName: "triangle.fill")
                .font(.system(size: 12))
                .foregroundStyle(color)
                .shadow(color: .primary.opacity(0.35), radius: 1)
        } else {
            Circle()
                .fill(color)
                .overlay(Circle().strokeBorder(.background, lineWidth: 1.5))
                .frame(width: 12, height: 12)
                .shadow(color: .primary.opacity(0.35), radius: 1)
        }
    }

    /// Selects the role whose dot is nearest the click (ChartHit's rule).
    private func select(at loc: CGPoint, geo: GeometryProxy) {
        guard let plot = proxy.plotFrame else { return }
        let origin = geo[plot].origin
        let placed: [CGPoint?] = points.map { j in
            guard let x = proxy.position(forX: min(j.ageDays ?? 0, RelevanceScatter.maxAge)),
                  let y = proxy.position(forY: j.relevance ?? 0) else { return nil }
            return CGPoint(x: x + origin.x, y: y + origin.y)
        }
        if let i = ChartHit.nearest(to: loc, among: placed) { jobs.selection = points[i].key }
    }
}

private struct FitBars: View {
    @Environment(JobsModel.self) private var jobs
    let stats: JobsStats
    var scrollsVertically: Bool = true

    var body: some View {
        let codes = Job.roleFitOrder + ["none"]
        LabeledBars(
            rows: codes.map { code in
                let selected = jobs.filter.fits.contains(code)
                let on = jobs.filter.fits.isEmpty || selected
                return BarRow(
                    id: code,
                    label: Job.label(for: code),
                    segments: [(stats.fit[code] ?? 0, fitColor(code: code).opacity(on ? 1 : 0.3))],
                    isSelected: selected
                )
            },
            accessibilityHint: "Toggles fit filter",
            scrollsVertically: scrollsVertically
        ) { code in
            jobs.filter.fits.formSymmetricDifference([code])
        }
    }
}

/// One row of a labeled bar list: segments stack left to right.
/// Multi-segment or highlighted rows must supply non-color metadata (`badge` or `detailText`)
/// and an explicit `accessibilityDetail` so information is never conveyed by color alone.
struct BarRow: Identifiable {
    var id: String
    var label: String
    var segments: [(n: Int, color: Color)]
    var isSelected: Bool
    var badge: String?
    var detailText: String?
    var accessibilityDetail: String?

    var total: Int { segments.reduce(0) { $0 + $1.n } }

    /// Full VoiceOver label combining the row label, total count, and any structured detail.
    var accessibilityLabel: String {
        if let accessibilityDetail, !accessibilityDetail.isEmpty {
            return "\(label): \(total), \(accessibilityDetail)"
        }
        return "\(label): \(total)"
    }

    init(
        id: String,
        label: String,
        segments: [(n: Int, color: Color)],
        isSelected: Bool = false,
        badge: String? = nil,
        detailText: String? = nil,
        accessibilityDetail: String? = nil
    ) {
        let hasBadge = badge.map { !$0.isEmpty } ?? false
        let hasDetail = detailText.map { !$0.isEmpty } ?? false
        let hasA11yDetail = accessibilityDetail.map { !$0.isEmpty } ?? false
        if segments.count > 1 {
            precondition(
                hasBadge || hasDetail,
                "Multi-segment BarRow requires non-color badge or detailText metadata"
            )
            precondition(
                hasA11yDetail,
                "Multi-segment BarRow requires an explicit accessibilityDetail"
            )
        }
        if hasBadge || hasDetail {
            precondition(
                hasA11yDetail,
                "BarRow with badge or detailText requires an explicit accessibilityDetail"
            )
        }
        self.id = id
        self.label = label
        self.segments = segments
        self.isSelected = isSelected
        self.badge = badge
        self.detailText = detailText
        self.accessibilityDetail = accessibilityDetail
    }
}

/// Horizontal bars with the label beside each bar and the count after it:
/// legible at card size, and each row is one accessible element. With onTap,
/// rows are 24pt minimum-target buttons with non-color selection cues.
struct LabeledBars: View {
    let rows: [BarRow]
    var accessibilityHint: String? = nil
    var scrollsVertically: Bool = true
    var onTap: ((String) -> Void)? = nil
    @ScaledMetric(relativeTo: .caption) private var labelWidth: CGFloat = 104
    @ScaledMetric(relativeTo: .caption2) private var countWidth: CGFloat = 32
    @ScaledMetric(relativeTo: .caption) private var barHeight: CGFloat = 9

    var body: some View {
        let top = max(rows.map(\.total).max() ?? 0, 1)
        if scrollsVertically {
            ScrollView(.vertical) {
                rowsStack(top: top)
                    .padding(.trailing, 2)
            }
            .scrollIndicators(.visible)
        } else {
            rowsStack(top: top)
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
        }
    }

    private func rowsStack(top: Int) -> some View {
        // Rows are HStacks with scaled label and count widths, not GridRows:
        // modifiers on a GridRow reach each cell, which would make three
        // VoiceOver elements per row.
        VStack(alignment: .leading, spacing: 4) {
            ForEach(rows) { row in
                if let onTap {
                    Button {
                        onTap(row.id)
                    } label: {
                        barRowContent(row, top: top)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .accessibleHitTarget(minWidth: 24, minHeight: 24)
                    .accessibilityLabel(row.accessibilityLabel)
                    .accessibilityHint(accessibilityHint ?? "")
                    .accessibilitySelectable(row.isSelected)
                } else {
                    barRowContent(row, top: top)
                        .accessibilityElement(children: .ignore)
                        .accessibilityLabel(row.accessibilityLabel)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    private func barRowContent(_ row: BarRow, top: Int) -> some View {
        HStack(spacing: 6) {
            HStack(spacing: 3) {
                if row.isSelected {
                    Image(systemName: "checkmark")
                        .font(.caption2.weight(.bold))
                        .foregroundStyle(Color.accentColor)
                        .accessibilityHidden(true)
                }
                Text(verbatim: row.label)
                    .font(row.isSelected ? .caption.bold() : .caption)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            .frame(width: labelWidth, alignment: .leading)
            GeometryReader { geo in
                HStack(spacing: 0) {
                    ForEach(Array(row.segments.enumerated()), id: \.offset) { _, s in
                        Rectangle().fill(s.color)
                            .frame(width: geo.size.width * CGFloat(s.n) / CGFloat(top))
                    }
                }
                .clipShape(RoundedRectangle(cornerRadius: 2))
            }
            .frame(minWidth: 32, maxWidth: .infinity)
            .frame(height: barHeight)
            if let badge = row.badge, !badge.isEmpty {
                Text(verbatim: badge)
                    .font(.caption2.weight(.semibold))
                    .padding(.horizontal, 4)
                    .padding(.vertical, 1)
                    .overlay(
                        Capsule()
                            .strokeBorder(Color.secondary.opacity(0.6), lineWidth: 0.75)
                    )
                    .lineLimit(1)
                    .fixedSize()
            }
            if let detailText = row.detailText, !detailText.isEmpty {
                Text(verbatim: detailText)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .fixedSize()
            }
            Text("\(row.total)")
                .font(.caption2.monospacedDigit())
                .foregroundStyle(.secondary)
                .lineLimit(1)
                .minimumScaleFactor(0.75)
                .frame(width: countWidth, alignment: .trailing)
        }
        .padding(.horizontal, row.isSelected ? 4 : 2)
        .padding(.vertical, 2)
        .background(
            row.isSelected ? Color.accentColor.opacity(0.1) : Color.clear,
            in: RoundedRectangle(cornerRadius: 4)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 4)
                .strokeBorder(row.isSelected ? Color.accentColor : Color.clear, lineWidth: 1)
        )
    }
}

private struct AgeBars: View {
    let stats: JobsStats

    private struct Row: Identifiable {
        var label: String
        var source: String
        var n: Int
        var id: String { label + source }
    }

    var body: some View {
        let rows = stats.age.flatMap { [Row(label: $0.label, source: "Board date", n: $0.posted),
                                        Row(label: $0.label, source: "First seen", n: $0.seen)] }
        Chart(rows) { r in
            BarMark(x: .value("Age", r.label), y: .value("Roles", r.n))
                .foregroundStyle(by: .value("Dated by", r.source))
        }
        .chartForegroundStyleScale(["Board date": Color.accentColor, "First seen": Color.accentColor.opacity(0.35)])
        .chartLegend(position: .bottom, spacing: 2)
        .accessibilityLabel("Age: " + stats.age.map { "\($0.label) \($0.posted + $0.seen)" }.joined(separator: ", "))
    }
}

/// Stated yearly pay, by the middle of each role's range.
private struct PayBars: View {
    let salary: JobsStats.Salary

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            if salary.listed == 0 {
                ContentUnavailableView("No stated pay", systemImage: "banknote")
            } else {
                Chart(salary.buckets) { b in
                    BarMark(x: .value("Pay", b.label), y: .value("Roles", b.n))
                        .foregroundStyle(SemanticTone.info.foreground)
                }
                .accessibilityLabel("Pay: " + salary.buckets.map { "\($0.label) \($0.n)" }.joined(separator: ", "))
            }
            Text(verbatim: caption)
                .font(.caption)
                .foregroundStyle(.secondary)
        }
    }

    private var caption: String {
        var parts = ["\(salary.listed) state pay"]
        if salary.listed > 0 { parts[0] += ", median \(Job.Pay.short(salary.median))" }
        if salary.other > 0 { parts.append("\(salary.other) in another currency") }
        parts.append("\(salary.unlisted) none")
        return parts.joined(separator: " · ")
    }
}

private struct KeywordBars: View {
    let stats: JobsStats
    var scrollsVertically: Bool = true

    var body: some View {
        let rows = Array(stats.keywords.prefix(8))
        if rows.isEmpty {
            ContentUnavailableView("No keywords", systemImage: "text.magnifyingglass")
        } else {
            LabeledBars(rows: rows.map {
                let isTarget = $0.target == true
                return BarRow(
                    id: $0.term,
                    label: $0.term,
                    segments: [($0.n, isTarget ? SemanticTone.healthy.foreground : Color.secondary.opacity(0.5))],
                    badge: isTarget ? "Target" : nil,
                    accessibilityDetail: isTarget ? "in target summary" : nil
                )
            }, scrollsVertically: scrollsVertically)
        }
    }
}

private struct CompanyBars: View {
    let stats: JobsStats
    var scrollsVertically: Bool = true

    var body: some View {
        let top = Array(stats.companies.prefix(8))
        if top.isEmpty {
            ContentUnavailableView("No companies", systemImage: "building.2")
        } else {
            LabeledBars(rows: top.map {
                BarRow(
                    id: $0.company,
                    label: $0.company,
                    segments: [($0.strong, SemanticTone.healthy.foreground), ($0.n - $0.strong, Color.secondary.opacity(0.4))],
                    detailText: "\($0.strong) strong",
                    accessibilityDetail: "\($0.strong) strong \($0.strong == 1 ? "fit" : "fits")"
                )
            }, scrollsVertically: scrollsVertically)
        }
    }
}

/// Remote first (stated scope vs unstated), then the states the
/// most roles name, then roles that name no state. Tapping filters.
private struct WhereBars: View {
    @Environment(JobsModel.self) private var jobs
    let stats: JobsStats
    var scrollsVertically: Bool = true
    static let remoteID = "\u{0}remote"

    var body: some View {
        let remote = stats.remoteListed ?? 0
        let unstated = stats.remoteScope?["unstated"] ?? 0
        var rows: [BarRow] = []
        if remote > 0 {
            let stated = max(remote - unstated, 0)
            rows.append(BarRow(
                id: Self.remoteID,
                label: "Remote",
                segments: [(stated, tint(remoteIn)),
                           (unstated, tint(remoteIn).opacity(0.45))],
                isSelected: jobs.filter.remoteOnly,
                detailText: "\(stated) scoped",
                accessibilityDetail: "\(stated) with stated scope, \(unstated) unstated"
            ))
        }
        for s in stats.statesByCount.prefix(remote > 0 ? 5 : 6) {
            let selected = jobs.filter.states.contains(s.code)
            rows.append(BarRow(id: s.code, label: s.code,
                               segments: [(s.n, tint(jobs.filter.states.isEmpty || selected))],
                               isSelected: selected))
        }
        if let none = stats.state?["none"], none > 0 {
            let selected = jobs.filter.states.contains("none")
            rows.append(BarRow(id: "none", label: "No state listed",
                               segments: [(none, tint(jobs.filter.states.isEmpty || selected).opacity(0.6))],
                               isSelected: selected))
        }
        return Group {
            if rows.isEmpty {
                ContentUnavailableView("No locations", systemImage: "mappin.slash")
            } else {
                LabeledBars(rows: rows, accessibilityHint: "Toggles location filter", scrollsVertically: scrollsVertically) { id in
                    if id == Self.remoteID {
                        jobs.filter.setRemoteOnly(!jobs.filter.remoteOnly)
                    } else {
                        jobs.filter.states.formSymmetricDifference([id])
                    }
                }
            }
        }
    }

    private var isClear: Bool { !jobs.filter.remoteOnly && jobs.filter.states.isEmpty }
    /// Remote roles are in the selection: only remote, widened to remote, or no place filter.
    private var remoteIn: Bool { jobs.filter.remoteOnly || jobs.filter.widensToRemote || isClear }

    private func tint(_ on: Bool) -> Color { Color.accentColor.opacity(on ? 1 : 0.3) }
}

// MARK: - Shared tints

/// Semantic tone for a role_fit option value ("none" for no reading).
func fitTone(code: String) -> SemanticTone {
    switch code {
    case "strong_fit": .healthy
    case "partial_fit": .info
    case "adjacent": .accent
    case "mismatch_seniority": .warning
    case "mismatch_domain": .neutral
    default: .neutral
    }
}

/// Tint for a role_fit option value ("none" for no reading).
func fitColor(code: String) -> Color {
    fitTone(code: code).foreground
}

private func fitColor(label: String) -> Color {
    let code = (Job.roleFitOrder + ["none"]).first { Job.label(for: $0) == label } ?? "none"
    return fitColor(code: code)
}
