import SwiftUI
import VaniApplyKit

/// The landing pane: what is new, what needs doing and whether the daily run is
/// healthy, with every card a way into the pane that owns the detail. All text
/// and ranking come from `HomeOverview` (VaniApplyKit, tested); this file lays
/// them out. A source that is still loading, or could not be read, has its own
/// look on every card: it never reads as zero or as fine.
struct HomeView: View {
    @Binding var section: Pane?
    @Environment(AppModel.self) private var model
    @Environment(JobsModel.self) private var jobs
    @Environment(PipelineModel.self) private var pipeline
    @State private var savingKey: String?

    private static let topRoleCount = 5
    private static let activityCount = 6

    var body: some View {
        let now = Date()
        let jobsReading = self.jobsReading
        let pipelineReading = self.pipelineReading
        ScrollView {
            VStack(alignment: .leading, spacing: 20) {
                Header(now: now, jobs: jobsReading, pipeline: pipelineReading, refreshing: jobs.loading || pipeline.loading, refresh: refresh)
                if showsGuidedSetupBanner(pipelineReading) {
                    GuidedSetupBanner { model.openOnboardingWizard() }
                }
                SetupCard(items: setupItems(pipelineReading), startGuidedSetup: { model.openOnboardingWizard() }) { go($0) }
                // Four tiles step down cleanly (4 -> 2 -> 1) on narrow windows or larger text;
                // pipeline health has its own card below, so it is not repeated as a tile.
                AdaptiveMetricGrid(minItemWidth: 140, maxColumns: 4, spacing: 12) {
                    jobTile(.new, "New roles", "sparkles", .blue, jobsReading) { $0.new }
                    jobTile(.saved, "Saved", "bookmark.fill", .saved, jobsReading) { $0.saved }
                    jobTile(.applied, "Applied", "paperplane.fill", .applied, jobsReading) { $0.applied }
                    answersTile
                }
                .demoAnchor("home.tiles")
                TopRolesCard(jobs: jobs, savingKey: savingKey, save: save, open: open, showNew: { jobs.view = .new }, goJobs: { section = .jobs }, count: Self.topRoleCount)
                    .demoAnchor("home.top_roles")
                // Side by side, splitting the width, when there is room; stacked otherwise.
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .top, spacing: 12) { demoPipelineCard(pipelineReading, now: now); demoActivityCard }
                        .frame(minWidth: 640)
                    VStack(spacing: 12) { demoPipelineCard(pipelineReading, now: now); demoActivityCard }
                }
            }
            .paneColumn()
        }
        .background(.background)
        .navigationTitle("Home")
        .task {
            if jobs.page == nil, !jobs.loading { await jobs.refresh() }
        }
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            jobs.reloadAfterActivation()
        }
    }

    // MARK: - Readings

    private var jobsReading: Reading<JobCounts> {
        if let e = jobs.error { return .failed(e) }
        if let p = jobs.page { return .ready(JobCounts(page: p)) }
        return .pending
    }

    private var pipelineReading: Reading<PipelineStatus> {
        if let e = pipeline.error { return .failed(e) }
        if let s = pipeline.status { return .ready(s) }
        return .pending
    }

    /// The guided setup is offered on its own while the config has no boards.
    private func showsGuidedSetupBanner(_ reading: Reading<PipelineStatus>) -> Bool {
        guard case let .ready(s) = reading else { return false }
        return s.config.ok && (s.config.boards ?? 0) == 0
    }

    private func setupItems(_ reading: Reading<PipelineStatus>) -> [HomeOverview.SetupItem] {
        HomeOverview.setupItems(.init(
            storeError: model.storeError,
            answerCount: model.answers.count,
            pipeline: reading,
            browsers: HomeOverview.browserLink(chrome: Array(model.chromeStatus.values), safariEnabled: model.safariEnabled),
            // An agent running another copy's `vani` is not this app's agent.
            agentEnabled: model.agentStatus == .enabled && model.agentError == nil))
    }

    // MARK: - Actions

    private func go(_ target: HomeTarget) {
        section = switch target {
        case .jobs: .jobs
        case .pipeline: .pipeline
        case .answers: .answers
        case .activity: .activity
        case .browsers: .browsers
        case .settings: .settings
        }
    }

    private func refresh() {
        jobs.reload()
        Task { await pipeline.refresh() }
        model.reload()
    }

    private func save(_ job: Job) {
        guard savingKey == nil else { return }
        savingKey = job.key
        Task {
            await jobs.setMark(job.key, .saved)
            savingKey = nil
        }
    }

    /// Jobs lists New by default and clears its selection when the view
    /// changes, so the view is set first and the selection after.
    private func open(_ job: Job) {
        if jobs.view != .new { jobs.view = .new }
        jobs.selection = job.key
        section = .jobs
    }

    // MARK: - Tiles

    private func jobTile(_ view: JobView, _ title: String, _ symbol: String, _ tint: Color,
                         _ reading: Reading<JobCounts>, _ pick: (JobCounts) -> Int) -> some View {
        let value: Tile.Value
        var note: String?
        switch reading {
        case .pending: value = .loading
        case .failed: value = .unavailable("Could not read")
        case let .ready(c):
            value = .number(HomeOverview.count(pick(c)))
            if c.torn { note = "Ledger was mid-write" }
        }
        return Tile(title: title, symbol: symbol, tint: tint, value: value, note: note) {
            if jobs.view != view { jobs.view = view }
            section = .jobs
        }
    }

    private var answersTile: some View {
        let value: Tile.Value = model.storeError != nil ? .unavailable("Bank unreadable") : .number(HomeOverview.count(model.answers.count))
        return Tile(title: "Answers", symbol: "text.bubble.fill", tint: .purple, value: value,
                    note: model.storeError == nil && model.answers.isEmpty ? "Nothing saved yet" : nil) { section = .answers }
    }

    // MARK: - Cards

    private func pipelineCard(_ reading: Reading<PipelineStatus>, now: Date) -> some View {
        PipelineCard(reading: reading, error: pipeline.error, checkedAt: pipeline.checkedAt, now: now,
                     refresh: { Task { await pipeline.refresh() } }, open: { section = .pipeline })
    }

    private func demoPipelineCard(_ reading: Reading<PipelineStatus>, now: Date) -> some View {
        pipelineCard(reading, now: now).demoAnchor("home.pipeline")
    }

    private var demoActivityCard: some View { activityCard.demoAnchor("home.activity") }

    private var activityCard: some View {
        ActivityCard(rows: HomeOverview.recentActivity(model.activity, limit: Self.activityCount),
                     storeError: model.storeError, open: { section = .activity })
    }
}

extension PipelineHealth {
    /// The tint Home and Pipeline show this health in.
    var tint: Color {
        switch self {
        case .healthy: .healthy
        case .warning: .warning
        case .problem: .problem
        }
    }
}

// MARK: - Header

private struct Header: View {
    let now: Date
    let jobs: Reading<JobCounts>
    let pipeline: Reading<PipelineStatus>
    let refreshing: Bool
    let refresh: () -> Void

    var body: some View {
        HStack(alignment: .top) {
            VStack(alignment: .leading, spacing: 4) {
                Text(now, format: .dateTime.weekday(.wide).month(.wide).day())
                    .font(.subheadline).foregroundStyle(.secondary).textCase(.uppercase)
                Text(HomeOverview.greeting(hour: Calendar.current.component(.hour, from: now)))
                    .font(.largeTitle.weight(.bold))
                    .accessibleHeading(.h1)
                Text(HomeOverview.statusLine(jobs: jobs, pipeline: pipeline, now: now, timeText: Self.timeText(now: now)))
                    .font(.title3).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
            Spacer(minLength: 12)
            AccessibleBusyButton("Refresh", busyLabel: "Refreshing", systemImage: "arrow.clockwise", isBusy: refreshing, action: refresh)
                .disabled(refreshing)
                .help("Read roles, pipeline status and answers again")
        }
    }

    /// Today's times as "6:02 AM"; earlier ones with their date.
    static func timeText(now: Date) -> (Date) -> String {
        { d in
            Calendar.current.isDate(d, inSameDayAs: now)
                ? d.formatted(date: .omitted, time: .shortened)
                : d.formatted(date: .abbreviated, time: .shortened)
        }
    }
}

// MARK: - Card and tile chrome

private struct Card<Content: View, Trailing: View>: View {
    let title: String
    let symbol: String
    @ViewBuilder var trailing: Trailing
    @ViewBuilder var content: Content

    var body: some View {
        AccessibleSectionCard(
            title,
            headingLevel: .h2,
            style: .card(padding: 16, cornerRadius: 12, spacing: 12),
            symbol: symbol,
            trailing: { trailing },
            content: { content }
        )
    }
}

private struct Tile: View {
    enum Value {
        case loading
        case unavailable(String)
        case number(String)
        case text(String)
    }

    let title: String
    let symbol: String
    let tint: Color
    let value: Value
    var note: String?
    let action: () -> Void
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric(relativeTo: .body) private var minTileHeight: CGFloat = 112
    @ScaledMetric(relativeTo: .title) private var minValueHeight: CGFloat = 34
    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            VStack(alignment: .leading, spacing: 8) {
                tileHeader
                valueView
                Text(note ?? " ")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .lineLimit(dynamicTypeSize.isAccessibilitySize ? 3 : 2)
                    .fixedSize(horizontal: false, vertical: true)
                    .opacity(note == nil ? 0 : 1)
            }
            .padding(14)
            .frame(maxWidth: .infinity, minHeight: minTileHeight, maxHeight: .infinity, alignment: .topLeading)
            .background(.background.secondary, in: RoundedRectangle(cornerRadius: 12))
            .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(hovering ? AnyShapeStyle(tint.opacity(0.6)) : AnyShapeStyle(.separator)))
            .contentShape(RoundedRectangle(cornerRadius: 12))
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .accessibilityElement(children: .combine)
        .accessibilityHint("Opens \(title)")
    }

    @ViewBuilder private var tileHeader: some View {
        if dynamicTypeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 4) {
                HStack {
                    Image(systemName: symbol).foregroundStyle(tint).font(.title3)
                    Spacer(minLength: 4)
                    Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary)
                }
                Text(title)
                    .font(.subheadline.weight(.medium))
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }
        } else {
            HStack(spacing: 6) {
                Image(systemName: symbol).foregroundStyle(tint).font(.title3)
                Text(title)
                    .font(.subheadline.weight(.medium))
                    .foregroundStyle(.secondary)
                    .lineLimit(1)
                    .minimumScaleFactor(0.85)
                Spacer(minLength: 4)
                Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    @ViewBuilder private var valueView: some View {
        switch value {
        case .loading:
            AccessibleSpinner("Loading \(title)").frame(minHeight: minValueHeight, alignment: .leading)
        case let .unavailable(why):
            Label(why, systemImage: "exclamationmark.triangle.fill")
                .font(.headline)
                .foregroundStyle(.warning)
                .lineLimit(2)
                .fixedSize(horizontal: false, vertical: true)
                .frame(minHeight: minValueHeight, alignment: .leading)
        case let .number(n):
            Text(n)
                .metricValueStyle(.hero)
                .frame(minHeight: minValueHeight, alignment: .leading)
        case let .text(t):
            Text(t)
                .metricTextStyle(.prominent)
                .foregroundStyle(tint)
                .frame(minHeight: minValueHeight, alignment: .leading)
        }
    }
}

/// A line under a card's title that says why there is nothing to show.
private struct Placeholder: View {
    let symbol: String
    let text: String
    var tint: Color = .secondary

    var body: some View {
        Label(text, systemImage: symbol).foregroundStyle(tint).font(.callout)
            .frame(maxWidth: .infinity, alignment: .leading).padding(.vertical, 6)
    }
}

// MARK: - Setup

private struct GuidedSetupBanner: View {
    let start: () -> Void

    var body: some View {
        HStack(spacing: 14) {
            Image(systemName: "wand.and.stars")
                .font(.title2)
                .foregroundStyle(.tint)
            VStack(alignment: .leading, spacing: 3) {
                Text("Set up Vani").font(.headline)
                    .accessibleHeading(.h2)
                Text("Add starter boards, set your target summary and run a zero-spend test fetch in one guided flow.")
                    .font(.callout).foregroundStyle(.secondary)
            }
            Spacer(minLength: 12)
            Button("Start guided setup", action: start)
                .buttonStyle(.borderedProminent)
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.accentColor.opacity(0.08), in: RoundedRectangle(cornerRadius: 12))
        .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(Color.accentColor.opacity(0.25)))
    }
}

private struct SetupCard: View {
    let items: [HomeOverview.SetupItem]
    let startGuidedSetup: () -> Void
    let go: (HomeTarget) -> Void

    private var open: [HomeOverview.SetupItem] {
        let rank: (HomeOverview.SetupItem.State) -> Int = { s in
            switch s {
            case .problem: 0
            case .todo: 1
            case .unknown: 2
            case .done: 3
            }
        }
        return items.filter { $0.state != .done }.sorted { rank($0.state) < rank($1.state) }
    }

    var body: some View {
        let open = self.open
        if !open.isEmpty {
            Card(title: "Needs your attention", symbol: "checklist", trailing: {
                HStack(spacing: 10) {
                    Text("\(items.count - open.count) of \(items.count) ready").font(.caption).foregroundStyle(.secondary)
                    Button("Start guided setup", action: startGuidedSetup)
                        .controlSize(.small)
                }
            }, content: {
                VStack(spacing: 0) {
                    ForEach(Array(open.enumerated()), id: \.element.id) { i, item in
                        if i > 0 { Divider() }
                        Button { go(item.target) } label: {
                            HStack(spacing: 10) {
                                Image(systemName: symbol(item.state)).foregroundStyle(color(item.state)).frame(width: 20)
                                VStack(alignment: .leading, spacing: 2) {
                                    Text(item.title).fontWeight(.medium)
                                    Text(item.detail).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                                }
                                Spacer(minLength: 8)
                                Text(actionTitle(item)).font(.callout).foregroundStyle(.tint)
                                Image(systemName: "chevron.right").font(.caption).foregroundStyle(.secondary)
                            }
                            .padding(.vertical, 8)
                            .contentShape(Rectangle())
                        }
                        .buttonStyle(.plain)
                    }
                }
            })
        }
    }

    private func symbol(_ s: HomeOverview.SetupItem.State) -> String {
        switch s {
        case .done: "checkmark.circle.fill"
        case .todo: "circle.dashed"
        case .problem: "xmark.octagon.fill"
        case .unknown: "questionmark.circle.fill"
        }
    }

    private func color(_ s: HomeOverview.SetupItem.State) -> Color {
        switch s {
        case .done: SemanticTone.healthy.foreground
        case .todo: SemanticTone.info.foreground
        case .problem: SemanticTone.problem.foreground
        case .unknown: SemanticTone.warning.foreground
        }
    }

    private func actionTitle(_ item: HomeOverview.SetupItem) -> String {
        switch item.state {
        case .todo: "Set up"
        case .problem: "Fix"
        case .unknown: "Check"
        case .done: ""
        }
    }
}

// MARK: - Top roles

private struct TopRolesCard: View {
    let jobs: JobsModel
    let savingKey: String?
    let save: (Job) -> Void
    let open: (Job) -> Void
    let showNew: () -> Void
    let goJobs: () -> Void
    let count: Int

    var body: some View {
        Card(title: "Top new roles", symbol: "sparkles", trailing: {
            Button("All in Jobs", action: goJobs).buttonStyle(.link)
        }, content: { content })
    }

    @ViewBuilder private var content: some View {
        if let err = jobs.error {
            Placeholder(symbol: "exclamationmark.triangle.fill", text: "Could not load roles: \(HomeOverview.oneLine(err, max: 160))", tint: .warning)
            Button("Try again") { jobs.reload() }
        } else if jobs.page == nil {
            InlineLoadingStatus("Loading roles…")
        } else if jobs.view != .new {
            Placeholder(symbol: "line.3.horizontal.decrease.circle", text: "Jobs is showing “\(jobs.view.title)”, so the new roles are not loaded.")
            Button("Show new roles", action: showNew)
        } else {
            let top = HomeOverview.topRoles(jobs.jobs, limit: count)
            if top.isEmpty {
                empty
            } else {
                VStack(spacing: 0) {
                    ForEach(Array(top.enumerated()), id: \.element.key) { i, job in
                        if i > 0 { Divider() }
                        RoleRow(job: job, saving: savingKey == job.key, busy: savingKey != nil, save: { save(job) }, open: { open(job) })
                    }
                }
                if !jobs.filter.isEmpty || !jobs.query.isEmpty {
                    Text("Filtered by what Jobs has set.").font(.caption).foregroundStyle(.secondary)
                }
            }
        }
    }

    @ViewBuilder private var empty: some View {
        let hidden = (jobs.page?.count(.new) ?? 0) > 0 && (!jobs.filter.isEmpty || !jobs.query.isEmpty)
        if hidden {
            Placeholder(symbol: "line.3.horizontal.decrease.circle", text: "New roles exist, but the search or filters set in Jobs hide them.")
            Button("Open Jobs", action: goJobs)
        } else if (jobs.page?.count(.new) ?? 0) > 0 {
            Placeholder(symbol: "briefcase", text: "None of the new roles is open and unmarked.")
        } else {
            Placeholder(symbol: "tray", text: "No new roles right now." + (jobs.page?.pending?.footerNote.map { " \($0)." } ?? ""))
        }
    }
}

private struct RoleRow: View {
    let job: Job
    let saving: Bool
    let busy: Bool
    let save: () -> Void
    let open: () -> Void

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            VStack(alignment: .leading, spacing: 3) {
                Text(job.title).fontWeight(.semibold).lineLimit(2)
                HStack(spacing: 6) {
                    Text(job.company).foregroundStyle(.secondary)
                    if let w = job.whereLabel { Text("·").foregroundStyle(.secondary); Text(w).foregroundStyle(.secondary).lineLimit(1) }
                    if let age = job.ageLabel { Text("·").foregroundStyle(.secondary); Text(age).foregroundStyle(.secondary) }
                }
                .font(.callout)
                if let note = HomeOverview.fitNote(job) {
                    Text(note).font(.caption).foregroundStyle(.secondary).lineLimit(2)
                }
            }
            Spacer(minLength: 8)
            if let r = job.priority ?? job.relevance, r.isFinite {
                let score = Int(min(max(r, 0), 100).rounded())
                Text("\(score)")
                    .font(.caption.weight(.semibold)).monospacedDigit()
                    .padding(.horizontal, 7).padding(.vertical, 3)
                    .background(.tint.opacity(0.15), in: Capsule())
                    .accessibilityLabel(job.priority != nil ? "Priority \(score) out of 100" : "Relevance \(score) out of 100")
                    .help(job.priority != nil ? "Priority: relevance discounted by age" : "Relevance to your target summary")
            }
            AccessibleBusyButton("Save", busyLabel: "Saving", systemImage: "bookmark", isBusy: saving, action: save)
                .disabled(busy)
                .help("Save this role")
            Button(action: open) { Label("Open", systemImage: "arrow.right.circle") }
                .help("Open in Jobs")
        }
        .labelStyle(.titleAndIcon)
        .controlSize(.small)
        .padding(.vertical, 8)
    }
}

// MARK: - Pipeline

private struct PipelineCard: View {
    let reading: Reading<PipelineStatus>
    let error: String?
    let checkedAt: Date?
    let now: Date
    let refresh: () -> Void
    let open: () -> Void

    var body: some View {
        Card(title: "Pipeline", symbol: "waveform.path.ecg", trailing: {
            Button("Open Pipeline", action: open).buttonStyle(.link)
        }, content: {
            switch reading {
            case .pending:
                InlineLoadingStatus("Reading status…")
            case let .failed(why):
                Placeholder(symbol: "xmark.octagon.fill", text: "vani could not report its status: \(HomeOverview.oneLine(why, max: 200))", tint: .problem)
                Button("Try again", action: refresh)
            case let .ready(s):
                let health = s.health(at: now)
                let issues = s.issues(at: now)
                HStack(spacing: 8) {
                    Image(systemName: HomeOverview.healthSymbol(health)).foregroundStyle(health.tint).font(.title2)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(HomeOverview.healthTitle(health)).font(.title3.weight(.semibold))
                            .accessibleHeading(.h3)
                        Text(HomeOverview.runHeadline(s.lastRun, now: now)).font(.callout).foregroundStyle(.secondary)
                    }
                }
                if let board = PipelineBoard.present(s.lastRun) {
                    PipelineBoardView(board: board, compact: true)
                }
                ForEach(Array(issues.prefix(3).enumerated()), id: \.offset) { _, issue in
                    HStack(alignment: .top, spacing: 6) {
                        Image(systemName: issue.severity == .problem ? "xmark.circle.fill" : "exclamationmark.triangle.fill")
                            .foregroundStyle(issue.severity == .problem ? Color.problem : Color.warning)
                        Text(issue.title).font(.callout)
                    }
                }
                if issues.count > 3 {
                    Text("and \(issues.count - 3) more").font(.caption).foregroundStyle(.secondary)
                }
                if s.schedule.isUnkept {
                    Label("Schedule not kept: no daemon is running", systemImage: "calendar.badge.exclamationmark")
                        .font(.caption).foregroundStyle(.warning)
                } else if let next = s.schedule.nextRun {
                    Label("Next run \(next.formatted(date: .abbreviated, time: .shortened))", systemImage: "calendar")
                        .font(.caption).foregroundStyle(.secondary)
                } else if !s.schedule.ok {
                    Label("Next run unknown: the schedule could not be read", systemImage: "calendar.badge.exclamationmark")
                        .font(.caption).foregroundStyle(.warning)
                }
                if let checkedAt {
                    Text("Checked \(checkedAt.formatted(date: .omitted, time: .shortened))").font(.caption2).foregroundStyle(.secondary)
                }
            }
        })
    }
}

// MARK: - Activity

private struct ActivityCard: View {
    let rows: [HomeOverview.ActivityRow]
    let storeError: String?
    let open: () -> Void

    var body: some View {
        Card(title: "Recent activity", symbol: "clock.arrow.circlepath", trailing: {
            Button("See all", action: open).buttonStyle(.link)
        }, content: {
            if rows.isEmpty {
                if storeError != nil {
                    Placeholder(symbol: "exclamationmark.triangle.fill", text: "The activity log is unavailable: the answer bank could not be read.", tint: .warning)
                } else {
                    Placeholder(symbol: "clock", text: "No activity yet. Saves, fills and edits from your browsers and this app appear here.")
                }
            } else {
                VStack(spacing: 0) {
                    ForEach(rows) { row in
                        if row.id > 0 { Divider() }
                        HStack(spacing: 10) {
                            Image(systemName: row.symbol).frame(width: 18).foregroundStyle(.secondary)
                            VStack(alignment: .leading, spacing: 2) {
                                Text(row.title).lineLimit(1)
                                Text(row.detail).font(.caption).foregroundStyle(.secondary).lineLimit(1)
                            }
                            Spacer(minLength: 8)
                            if let at = row.at {
                                Text(at, style: .relative).font(.caption).foregroundStyle(.secondary).monospacedDigit()
                            } else {
                                Text("time unknown").font(.caption).foregroundStyle(.secondary)
                            }
                        }
                        .padding(.vertical, 6)
                    }
                }
            }
        })
    }
}
