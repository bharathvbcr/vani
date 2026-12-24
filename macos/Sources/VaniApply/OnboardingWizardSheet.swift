import SwiftUI
import VaniApplyKit

/// Guided first-run setup for Vani Apply, four steps:
/// 1. Watchlist boards (starter picks and a custom board, through the shared `JobsClient`)
/// 2. Target summary and the `identifying-words.txt` guard (through `TargetSummaryClient`)
/// 3. Model settings (opens the existing Settings pane; this sheet handles no API key)
/// 4. A zero-spend verification fetch (`vani run-once --list-only` through `PipelineModel`)
///
/// This is the only editor of the target summary and the identifying terms. It is
/// always dismissible and resumable: the active step is kept on `AppModel`.
/// Identifying terms are written by `vani` (merged into the list, never echoed back)
/// and are cleared from this sheet's state as soon as they are saved.
struct OnboardingWizardSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(JobsModel.self) private var jobs
    @Environment(PipelineModel.self) private var pipeline
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
    @Environment(\.dismiss) private var dismiss
    @AccessibilityFocusState private var stepHeadingFocused: Bool

    enum Step: Int, CaseIterable, Identifiable {
        case watchlist = 0
        case targetSummary = 1
        case modelSettings = 2
        case verifyFetch = 3

        var id: Int { rawValue }
        var title: String {
            switch self {
            case .watchlist: "1. Boards"
            case .targetSummary: "2. Target summary"
            case .modelSettings: "3. Model"
            case .verifyFetch: "4. Verify"
            }
        }

        var announcementTitle: String {
            switch self {
            case .watchlist: "Boards"
            case .targetSummary: "Target summary"
            case .modelSettings: "Model"
            case .verifyFetch: "Verify"
            }
        }
    }

    private struct StarterBoard: Identifiable {
        let ats: String
        let token: String
        let company: String
        var id: String { "\(ats):\(token)" }
    }

    private static let starterBoards: [StarterBoard] = [
        StarterBoard(ats: "gh", token: "stripe", company: "Stripe"),
        StarterBoard(ats: "gh", token: "anthropic", company: "Anthropic"),
        StarterBoard(ats: "gh", token: "cloudflare", company: "Cloudflare"),
        StarterBoard(ats: "lv", token: "netflix", company: "Netflix"),
    ]

    @State private var problem: String?
    @State private var notice: String?

    // Step 1
    @State private var boards: [WatchlistEntry] = []
    @State private var boardsLoading = false
    @State private var customATS = "gh"
    @State private var customToken = ""
    @State private var customCompany = ""
    @State private var boardBusy = false

    // Step 2
    @State private var summaryText = ""
    @State private var savedSummary: TargetSummary?
    @State private var identifyingWordsDraft = ""
    @State private var summaryBusy = false

    // Step 3
    @State private var modelChoices: ModelChoices?
    @State private var keychainStored: [String: Bool] = [:]
    @State private var modelsLoading = false
    @State private var modelsError: String?
    private let keyStore: any ModelKeyStore = KeychainModelKeyStore()

    // Step 4
    @State private var verificationStarted = false

    private var currentStep: Step { Step(rawValue: model.onboardingStep) ?? .watchlist }

    var body: some View {
        AdaptiveModalSheet(
            title: "Set up Vani",
            subtitle: "Go from an empty config to your first verified listing fetch in four steps. Close this sheet and resume any time.",
            titleFont: .title2.weight(.bold),
            minWidth: 520,
            idealWidth: 680,
            minHeight: 420,
            idealHeight: 560,
            dismissLabel: "Close",
            error: $problem
        ) {
            stepBar.demoAnchor("setup.steps")
        } content: {
            VStack(alignment: .leading, spacing: 14) {
                stepContent
            }
            .demoRegion("setup.content")
            .accessibilityFocused($stepHeadingFocused)
            if let notice {
                Label(notice, systemImage: "checkmark.circle.fill")
                    .font(.caption)
                    .foregroundStyle(.healthy)
            }
        } footerLeading: {
            if currentStep.rawValue > 0 {
                Button("Back") { go(to: currentStep.rawValue - 1) }
            }
        } primaryAction: {
            if currentStep.rawValue < Step.allCases.count - 1 {
                Button("Next") { go(to: currentStep.rawValue + 1) }
                    .keyboardShortcut(.defaultAction)
            } else {
                Button("Done", action: finish)
                    .keyboardShortcut(.defaultAction)
                    .demoAction("setup.finish", finish)
            }
        }
        .task {
            await loadBoards()
            await loadSummary()
            await loadModels()
            await pipeline.refresh(interactive: false)
        }
        .onChange(of: model.onboardingStep) { _, newStep in
            if Step(rawValue: newStep) == .modelSettings {
                Task { await loadModels() }
            }
        }
    }

    private func go(to step: Int) {
        let clamped = max(0, min(Step.allCases.count - 1, step))
        let changed = clamped != model.onboardingStep
        problem = nil
        notice = nil
        model.onboardingStep = clamped
        if changed, let target = Step(rawValue: clamped) {
            feedback?.announceStatus("Step \(target.rawValue + 1) of \(Step.allCases.count): \(target.announcementTitle)")
            Task { @MainActor in
                stepHeadingFocused = true
            }
        }
    }

    private func finish() {
        jobs.reload()
        Task { await pipeline.refresh() }
        dismiss()
    }

    private func addCustomBoard() {
        let tok = customToken.trimmingCharacters(in: .whitespacesAndNewlines)
        let co = customCompany.trimmingCharacters(in: .whitespacesAndNewlines)
        Task { await addBoard(ats: customATS, token: tok, company: co.isEmpty ? tok : co) }
    }

    private func testFetch() {
        verificationStarted = true
        Task { await pipeline.startRun(ManualRunOptions(listOnly: true, noDigest: true), remember: false) }
    }

    // MARK: - Chrome

    private var stepBar: some View {
        WrapLayout(spacing: 8) {
            ForEach(Step.allCases) { step in
                let active = step == currentStep
                Button { go(to: step.rawValue) } label: {
                    Text(step.title)
                        .font(.caption.weight(active ? .semibold : .regular))
                        .padding(.horizontal, 10)
                        .padding(.vertical, 5)
                        .background(active ? Color.accentColor.opacity(0.16) : Color.secondary.opacity(0.1), in: Capsule())
                        .foregroundStyle(active ? Color.accentColor : Color.primary)
                }
                .buttonStyle(.plain)
                .accessibilitySelectable(active)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private var stepContent: some View {
        switch currentStep {
        case .watchlist: watchlistStep
        case .targetSummary: targetSummaryStep
        case .modelSettings: modelSettingsStep
        case .verifyFetch: verifyFetchStep
        }
    }

    // MARK: - Step 1: Boards

    private var watchlistStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Add at least one company board. Vani adds each board's API host to allowed_hosts.")
                .font(.callout).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            VStack(alignment: .leading, spacing: 6) {
                Text("Starter boards").font(.subheadline.weight(.semibold))
                    .accessibleHeading(.h2)
                WrapLayout(spacing: 8) {
                    ForEach(Self.starterBoards) { starter in
                        let exists = boards.contains { $0.ats == starter.ats && $0.token == starter.token }
                        Button {
                            Task { await addBoard(ats: starter.ats, token: starter.token, company: starter.company) }
                        } label: {
                            Label(starter.company, systemImage: exists ? "checkmark.circle.fill" : "plus.circle")
                        }
                        .disabled(boardBusy || exists)
                        .controlSize(.small)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }

            VStack(alignment: .leading, spacing: 8) {
                Text("A custom board").font(.subheadline.weight(.semibold))
                    .accessibleHeading(.h2)
                AdaptiveMetricGrid(minItemWidth: 180, maxColumns: 2, spacing: 8, rowSpacing: 8) {
                    Picker("ATS", selection: $customATS) {
                        Text("Greenhouse (gh)").tag("gh")
                        Text("Lever (lv)").tag("lv")
                        Text("Ashby (ab)").tag("ab")
                        Text("SmartRecruiters (sr)").tag("sr")
                        Text("Rippling (rp)").tag("rp")
                        Text("Workable (wk)").tag("wk")
                    }
                    .labelsHidden()
                    .accessibilityLabel("ATS platform")
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .demoChoice("setup.ats", $customATS, options: ["gh", "lv", "ab", "sr", "rp", "wk"].map { ($0, $0) })
                    TextField("Board token", text: $customToken, prompt: Text("Board token (e.g. stripe)"))
                        .textFieldStyle(.roundedBorder)
                        .accessibilityLabel("Board token")
                        .demoText("setup.token", $customToken)
                    TextField("Company name", text: $customCompany, prompt: Text("Company name (optional)"))
                        .textFieldStyle(.roundedBorder)
                        .accessibilityLabel("Company name")
                        .demoText("setup.company", $customCompany)
                }
                HStack {
                    Spacer()
                    let cannotAdd = boardBusy || customToken.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                    Button("Add", action: addCustomBoard)
                        .disabled(cannotAdd)
                        .demoAction("setup.add_board", enabled: !cannotAdd, addCustomBoard)
                }
            }

            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text("Configured boards (\(boards.count))").font(.subheadline.weight(.semibold))
                        .accessibleHeading(.h2)
                    if boardsLoading { AccessibleSpinner("Loading configured boards") }
                }
                if boards.isEmpty {
                    Text("No boards configured yet.").font(.callout).foregroundStyle(.secondary)
                } else {
                    ForEach(boards) { b in
                        HStack {
                            Text(b.title).fontWeight(.medium)
                            Text("\(b.kind) · \(b.token)").font(.caption).foregroundStyle(.secondary)
                            Spacer()
                            // A careers-page board is identified by its URL, which this sheet does not edit.
                            if !b.isPage {
                                Button("Remove") { Task { await removeBoard(b) } }
                                    .controlSize(.small)
                                    .disabled(boardBusy)
                            }
                        }
                        .padding(.vertical, 2)
                    }
                }
            }
        }
    }

    // MARK: - Step 2: Target summary and identifying words

    private var targetSummaryStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Describe the roles you are looking for without identifying details. Vani checks the text against identifying-words.txt before it goes to any model, and refuses it when a term matches.")
                .font(.callout).foregroundStyle(.secondary)

            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text("Identifying-words guard").font(.subheadline.weight(.semibold))
                        .accessibleHeading(.h2)
                    Spacer()
                    if let s = savedSummary {
                        Label(s.identifyingWordsOK ? "Ready" : "Needs terms",
                              systemImage: s.identifyingWordsOK ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                            .font(.caption)
                            .foregroundStyle(s.identifyingWordsOK ? Color.healthy : Color.warning)
                    }
                }
                if let path = savedSummary?.identifyingWordsPath, !path.isEmpty {
                    Text(verbatim: DemoMode.shown(path)).font(.caption.monospaced()).foregroundStyle(.secondary).textSelection(.enabled)
                }
                Text("One identifying term per line (a name, an email, a handle, an employer). New terms are added to the list that is there; Vani keeps the file private (0600) and never shows or sends the terms.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                AccessibleTextEditor("Identifying terms to add", text: $identifyingWordsDraft)
                    .font(.body)
                    .frame(minHeight: 68)
                    .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
                    .demoText("setup.identifying_words", $identifyingWordsDraft)
                HStack {
                    Spacer()
                    Button("Add identifying words") { Task { await saveIdentifyingWords() } }
                        .disabled(summaryBusy || identifyingWordsDraft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }

            VStack(alignment: .leading, spacing: 6) {
                Text("Target summary").font(.subheadline.weight(.semibold))
                    .accessibleHeading(.h2)
                AccessibleTextEditor("Target summary", text: $summaryText)
                    .font(.body)
                    .frame(minHeight: 84)
                    .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
                    .demoText("setup.target_summary", $summaryText)
                let byteCount = summaryText.utf8.count
                let overLimit = savedSummary.map { byteCount > $0.maxBytes } ?? false
                HStack {
                    if let maxBytes = savedSummary?.maxBytes {
                        if overLimit {
                            Label(
                                "\(byteCount) of \(maxBytes) bytes — over limit by \(byteCount - maxBytes) bytes. Shorten to save.",
                                systemImage: "exclamationmark.triangle.fill"
                            )
                            .font(.caption)
                            .foregroundStyle(.problem)
                            .fixedSize(horizontal: false, vertical: true)
                        } else {
                            Text("\(byteCount) of \(maxBytes) bytes")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                    Spacer()
                    Button("Save target summary") { Task { await saveTargetSummary() } }
                        .disabled(summaryBusy || overLimit)
                }
            }
        }
    }

    // MARK: - Step 3: Model settings

    private enum ReadinessBadgeStyle {
        case ready
        case missing
        case optional

        var title: String {
            switch self {
            case .ready: "Ready"
            case .missing: "Key missing"
            case .optional: "Optional"
            }
        }

        var symbol: String? {
            switch self {
            case .ready: "checkmark.circle.fill"
            case .missing: "exclamationmark.triangle.fill"
            case .optional: nil
            }
        }

        var foreground: Color {
            switch self {
            case .ready: .healthy
            case .missing: .warning
            case .optional: .secondary
            }
        }

        var background: Color {
            switch self {
            case .ready: SemanticTone.healthy.surfaceFill
            case .missing: SemanticTone.warning.surfaceFill
            case .optional: Color.secondary.opacity(0.12)
            }
        }
    }

    private var modelSettingsStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Review your configured AI models and Keychain status. API keys are managed in Settings and never entered here. A zero-spend test fetch in the next step needs no key.")
                .font(.callout).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            if let modelsError {
                Text(modelsError)
                    .font(.caption)
                    .foregroundStyle(.warning)
                    .fixedSize(horizontal: false, vertical: true)
            }

            VStack(alignment: .leading, spacing: 10) {
                decisionReadinessCard
                languageReadinessCard
                autofillReadinessCard
            }

            HStack(spacing: 10) {
                Button("Open model settings") {
                    model.onboardingStep = Step.modelSettings.rawValue
                    model.pane = .settings
                    dismiss()
                }
                Button {
                    Task { await loadModels() }
                } label: {
                    Label("Refresh status", systemImage: "arrow.clockwise")
                }
                .disabled(modelsLoading)
                if modelsLoading {
                    AccessibleSpinner("Checking model status")
                }
            }

            if let sched = pipeline.status?.schedule, sched.ok {
                Label("Daily at \(sched.dailyAt ?? "08:30") · timezone \(sched.timezone ?? TimeZone.current.identifier)",
                      systemImage: "clock")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }
        }
    }

    private var decisionReadinessCard: some View {
        let choice = modelChoices?.decision.choices.first(where: { $0.id == modelChoices?.decision.provider })
        let providerLabel = choice?.label ?? (modelChoices?.decision.provider ?? "OpenRouter")
        let modelName = modelChoices?.decision.model ?? ""
        let subtitle: String = {
            if modelChoices == nil { return modelsLoading ? "Checking configuration…" : "Unavailable" }
            if modelName.isEmpty { return "Not configured" }
            return "\(providerLabel) · \(modelName)"
        }()
        let service = choice?.keychainService ?? modelChoices?.decision.readiness?.keychainService ?? ""
        let keyExists = !service.isEmpty && keychainStored[service] == true
        let ready = keyExists || (modelChoices?.decision.readiness?.ready == true)
        let configured = !modelName.isEmpty
        let badge: ReadinessBadgeStyle = !configured ? .optional : (ready ? .ready : .missing)
        let detail: String = {
            if !configured {
                return "Configure a decision model in Settings to enable automated posting triage."
            }
            if keyExists {
                return "Key saved in login Keychain (\(service))."
            }
            if let r = modelChoices?.decision.readiness, r.ready {
                return r.detail.isEmpty ? "Credentials available." : r.detail
            }
            let envList = (choice?.keyEnvs ?? modelChoices?.decision.readiness?.keyEnvs ?? []).joined(separator: " or ")
            if !envList.isEmpty, !service.isEmpty {
                return "Needs \(envList) or login Keychain item \(service). Daemon triage stays disabled without it."
            }
            return modelChoices?.decision.readiness?.detail ?? "API key not found in environment or login Keychain."
        }()
        return readinessCard(title: "Decision model", subtitle: subtitle, badge: badge, detail: detail)
    }

    private var languageReadinessCard: some View {
        let llm = modelChoices?.llm
        let configured = llm != nil && !(llm?.provider.isEmpty ?? true) && !(llm?.model.isEmpty ?? true)
        let providerLabel = llm?.choices.first(where: { $0.id == llm?.provider })?.label ?? (llm?.provider ?? "")
        let subtitle: String = {
            if modelChoices == nil { return modelsLoading ? "Checking configuration…" : "Unavailable" }
            if !configured { return "Not configured" }
            return "\(providerLabel) · \(llm?.model ?? "")"
        }()
        let service = llm?.choices.first(where: { $0.id == llm?.provider })?.keychainService
            ?? llm?.readiness?.keychainService ?? ""
        let keyExists = !service.isEmpty && keychainStored[service] == true
        let ready = keyExists || (llm?.readiness?.ready == true)
        let badge: ReadinessBadgeStyle = !configured ? .optional : (ready ? .ready : .missing)
        let detail: String = {
            if !configured {
                return "Configure Claude or Google AI Studio in Settings to enable drafts, diagnostics, and Manvi autofill."
            }
            if keyExists {
                return "Key saved in login Keychain (\(service))."
            }
            if let r = llm?.readiness, r.ready {
                return r.detail.isEmpty ? "Credentials available." : r.detail
            }
            if llm?.provider == "anthropic" {
                return "Uses anthropic-account or ANTHROPIC_API_KEY. Pick an account in Settings."
            }
            if !service.isEmpty {
                return "Needs login Keychain item \(service) or provider API key in Settings."
            }
            return llm?.readiness?.detail ?? "Credentials missing for the configured language model."
        }()
        return readinessCard(title: "Language model", subtitle: subtitle, badge: badge, detail: detail)
    }

    private var autofillReadinessCard: some View {
        let af = modelChoices?.autofill
        let provider = af?.provider ?? "claude-code"
        let providerLabel: String = {
            switch provider {
            case "claude-code": "Claude CLI"
            case "antigravity": "Antigravity CLI"
            case "manvi": "Manvi"
            default: provider.isEmpty ? "Claude CLI" : provider
            }
        }()
        let modelName = af?.model ?? ""
        let subtitle: String = {
            if modelChoices == nil { return modelsLoading ? "Checking configuration…" : "Unavailable" }
            return modelName.isEmpty ? providerLabel : "\(providerLabel) · \(modelName)"
        }()
        let manviKeyExists = provider == "manvi"
            && !(af?.keychainService.isEmpty ?? true)
            && keychainStored[af?.keychainService ?? ""] == true
        let ready = manviKeyExists || (af?.ready ?? true)
        let configured = af?.configured ?? true
        let badge: ReadinessBadgeStyle = !configured ? .optional : (ready ? .ready : .missing)
        let detail: String = {
            if manviKeyExists, let svc = af?.keychainService {
                return "Key saved in login Keychain (\(svc))."
            }
            if let d = af?.detail, !d.isEmpty {
                return d
            }
            return "Uses your local CLI login."
        }()
        return readinessCard(title: "Autofill", subtitle: subtitle, badge: badge, detail: detail)
    }

    private func readinessCard(
        title: String,
        subtitle: String,
        badge: ReadinessBadgeStyle,
        detail: String
    ) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .top, spacing: 10) {
                VStack(alignment: .leading, spacing: 2) {
                    Text(title)
                        .font(.subheadline.weight(.semibold))
                    Text(verbatim: subtitle)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                }
                Spacer(minLength: 8)
                HStack(spacing: 4) {
                    if let symbol = badge.symbol {
                        Image(systemName: symbol)
                    }
                    Text(badge.title)
                }
                .font(.caption.weight(.medium))
                .padding(.horizontal, 8)
                .padding(.vertical, 3)
                .background(badge.background, in: Capsule())
                .foregroundStyle(badge.foreground)
            }
            Text(detail)
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(.background.secondary, in: RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10).strokeBorder(.separator.opacity(0.6)))
    }

    // MARK: - Step 4: Verify fetch (--list-only)

    private var verifyFetchStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Run a zero-spend verification fetch (`vani run-once --list-only`): it lists postings from your boards and calls no model.")
                .font(.callout).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            HStack(spacing: 12) {
                let cannotFetch = boards.isEmpty || pipeline.runBlocker != nil
                Button(action: testFetch) {
                    Label(pipeline.runInProgress ? "Fetching…" : "Run zero-spend test fetch", systemImage: "play.fill")
                }
                .disabled(cannotFetch)
                .demoAction("setup.fetch", enabled: !cannotFetch, testFetch)

                if pipeline.runInProgress || pipeline.startingRun {
                    AccessibleSpinner("Running test fetch")
                }
            }

            if boards.isEmpty {
                Text("Add at least one board in step 1 before running a verification fetch.")
                    .font(.caption).foregroundStyle(.warning)
            } else if let blocker = pipeline.runBlocker {
                Text(blocker).font(.caption).foregroundStyle(.secondary)
            }
            if let err = pipeline.runError {
                InlineErrorBanner(message: err, announce: false)
            }

            if let last = pipeline.status?.lastRun, verificationStarted || last.state != .never {
                VStack(alignment: .leading, spacing: 4) {
                    Text("Latest run").font(.subheadline.weight(.semibold))
                        .accessibleHeading(.h2)
                    Text(HomeOverview.runHeadline(last, now: Date())).font(.callout)
                    if let total = pipeline.status?.ledger.total, total > 0 {
                        Text("\(HomeOverview.count(total)) postings in the ledger").font(.caption).foregroundStyle(.secondary)
                    }
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(.background.secondary, in: RoundedRectangle(cornerRadius: 8))
            }
        }
    }

    // MARK: - Actions (shared VaniApplyKit clients)

    private func loadModels() async {
        modelsLoading = true
        modelsError = nil
        let client = model.draftSettings.modelSwitchClient(vaniBinary: model.vaniBinary)
        let store = keyStore
        let result = await BlockingWork.run { () -> (ModelChoices, [String: Bool]) in
            let choices = try client.load()
            var stored: [String: Bool] = [:]
            for item in choices.keyItems {
                if let exists = store.exists(service: item.service) {
                    stored[item.service] = exists
                }
            }
            return (choices, stored)
        }
        modelsLoading = false
        switch result {
        case let .success((choices, stored)):
            modelChoices = choices
            keychainStored = stored
        case let .failure(err):
            modelsError = UserFacingErrorMapper.map(err).message
        }
    }

    private func loadBoards() async {
        boardsLoading = true
        let client = model.jobsClient
        let result = await BlockingWork.run { try client.watchlist() }
        boardsLoading = false
        switch result {
        case let .success(list): boards = list
        case let .failure(err): problem = UserFacingErrorMapper.map(err).message
        }
    }

    private func addBoard(ats: String, token: String, company: String) async {
        boardBusy = true
        problem = nil
        let client: JobsClient
        do { client = try model.boardWriteClient() } catch {
            boardBusy = false
            problem = UserFacingErrorMapper.map(error).message
            return
        }
        let result = await BlockingWork.run { try client.addBoard(ats: ats, token: token, company: company, allowHost: true) }
        boardBusy = false
        switch result {
        case .success:
            customToken = ""
            customCompany = ""
            await loadBoards()
            await pipeline.refresh(interactive: false)
        case let .failure(err):
            problem = UserFacingErrorMapper.map(err).message
        }
    }

    private func removeBoard(_ b: WatchlistEntry) async {
        boardBusy = true
        problem = nil
        let client: JobsClient
        do { client = try model.boardWriteClient() } catch {
            boardBusy = false
            problem = UserFacingErrorMapper.map(error).message
            return
        }
        let result = await BlockingWork.run { try client.removeBoard(ats: b.ats, token: b.token) }
        boardBusy = false
        switch result {
        case .success:
            await loadBoards()
            await pipeline.refresh(interactive: false)
        case let .failure(err):
            problem = UserFacingErrorMapper.map(err).message
        }
    }

    private func loadSummary() async {
        summaryBusy = true
        let client = model.targetSummaryClient
        let result = await BlockingWork.run { try client.load() }
        summaryBusy = false
        switch result {
        case let .success(s):
            savedSummary = s
            summaryText = s.text
        case let .failure(err):
            problem = UserFacingErrorMapper.map(err).message
        }
    }

    private func saveIdentifyingWords() async {
        summaryBusy = true
        problem = nil
        notice = nil
        let draft = identifyingWordsDraft
        let client = model.targetSummaryClient
        let result = await BlockingWork.run { try client.saveIdentifyingWords(draft) }
        summaryBusy = false
        switch result {
        case let .success(s):
            savedSummary = s
            identifyingWordsDraft = ""
            let message = "Added to identifying-words.txt."
            notice = message
            feedback?.announceStatus(message)
        case let .failure(err):
            problem = UserFacingErrorMapper.map(err).message
        }
    }

    private func saveTargetSummary() async {
        summaryBusy = true
        problem = nil
        notice = nil
        let text = summaryText
        let client = model.targetSummaryClient
        let result = await BlockingWork.run { try client.save(text) }
        summaryBusy = false
        switch result {
        case let .success(s):
            savedSummary = s
            summaryText = s.text
            let message = "Saved target_summary."
            notice = message
            feedback?.announceStatus(message)
            await pipeline.refresh(interactive: false)
        case let .failure(err):
            problem = UserFacingErrorMapper.map(err).message
        }
    }
}
