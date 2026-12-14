import SwiftUI
import VaniApplyKit

/// Guided 4-step first-run setup wizard for Vani Apply:
/// 1. Watchlist boards (starter picks + custom ATS board via shared `JobsClient`)
/// 2. Target summary & `identifying-words.txt` guard (via shared `TargetSummaryClient`)
/// 3. Decision API key & schedule timezone check (via `PipelineStatus` + `KeychainModelKeyStore`)
/// 4. Zero-spend verification fetch (`vani run-once --list-only` via `PipelineModel`)
///
/// Always dismissible and resumable: the active step is remembered on `AppModel`
/// so experienced users are never trapped and can pick up where they left off.
struct OnboardingWizardSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(JobsModel.self) private var jobs
    @Environment(PipelineModel.self) private var pipeline
    @Environment(\.dismiss) private var dismiss

    enum Step: Int, CaseIterable, Identifiable {
        case watchlist = 0
        case targetSummary = 1
        case apiKeyAndSchedule = 2
        case verifyFetch = 3

        var id: Int { rawValue }
        var title: String {
            switch self {
            case .watchlist: "1. Watchlist boards"
            case .targetSummary: "2. Target summary"
            case .apiKeyAndSchedule: "3. API key & schedule"
            case .verifyFetch: "4. Verify fetch"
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

    // Step 1: Watchlist
    @State private var boards: [WatchlistEntry] = []
    @State private var boardsLoading = false
    @State private var boardsProblem: String?
    @State private var customATS = "gh"
    @State private var customToken = ""
    @State private var customCompany = ""
    @State private var boardBusy = false

    // Step 2: Target summary & identifying-words.txt
    @State private var summaryText = ""
    @State private var savedSummary: TargetSummary?
    @State private var identifyingWordsDraft = ""
    @State private var summaryBusy = false
    @State private var summaryProblem: String?
    @State private var summaryNotice: String?

    // Step 3: Decision API key & schedule
    @State private var pastedKey = ""
    @State private var keyBusy = false
    @State private var keyProblem: String?
    @State private var keySavedNotice: String?
    private let keyStore: any ModelKeyStore = KeychainModelKeyStore()

    // Step 4: Verification --list-only fetch
    @State private var verificationStarted = false

    private var currentStep: Step {
        Step(rawValue: model.onboardingStep) ?? .watchlist
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            header
            stepBar
            Divider()
            ScrollView {
                stepContent
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.vertical, 4)
            }
            Divider()
            footer
        }
        .padding(20)
        .frame(width: 640, height: 540)
        .task {
            await loadBoards()
            await loadSummary()
            await pipeline.refresh(interactive: false)
        }
    }

    // MARK: - Chrome

    private var header: some View {
        HStack(alignment: .top) {
            VStack(alignment: .leading, spacing: 4) {
                Text("Set up Vani").font(.title2.weight(.bold))
                Text("Go from an empty config to your first verified listing fetch in four quick steps. You can close this sheet and resume anytime.")
                    .font(.callout).foregroundStyle(.secondary)
            }
            Spacer(minLength: 12)
            Button("Close") { dismiss() }
                .keyboardShortcut(.cancelAction)
        }
    }

    private var stepBar: some View {
        HStack(spacing: 8) {
            ForEach(Step.allCases) { step in
                let active = step == currentStep
                Button {
                    model.onboardingStep = step.rawValue
                } label: {
                    Text(step.title)
                        .font(.caption.weight(active ? .semibold : .regular))
                        .padding(.horizontal, 10)
                        .padding(.vertical, 5)
                        .background(active ? Color.accentColor.opacity(0.16) : Color.secondary.opacity(0.1), in: Capsule())
                        .foregroundStyle(active ? Color.accentColor : Color.primary)
                }
                .buttonStyle(.plain)
            }
        }
    }

    @ViewBuilder
    private var stepContent: some View {
        switch currentStep {
        case .watchlist: watchlistStep
        case .targetSummary: targetSummaryStep
        case .apiKeyAndSchedule: apiKeyStep
        case .verifyFetch: verifyFetchStep
        }
    }

    private var footer: some View {
        HStack {
            if currentStep.rawValue > 0 {
                Button("Back") {
                    model.onboardingStep = max(0, currentStep.rawValue - 1)
                }
            }
            Spacer()
            Button("Dismiss") { dismiss() }
            if currentStep.rawValue < Step.allCases.count - 1 {
                Button("Next") {
                    model.onboardingStep = min(Step.allCases.count - 1, currentStep.rawValue + 1)
                }
                .buttonStyle(.borderedProminent)
            } else {
                Button("Done") {
                    jobs.reload()
                    Task { await pipeline.refresh() }
                    dismiss()
                }
                .buttonStyle(.borderedProminent)
            }
        }
    }

    // MARK: - Step 1: Watchlist boards

    private var watchlistStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Add at least one company board to your watchlist. Vani automatically adds each board's API host to allowed_hosts.")
                .font(.callout).foregroundStyle(.secondary)

            VStack(alignment: .leading, spacing: 6) {
                Text("Quick-add starter boards").font(.subheadline.weight(.semibold))
                HStack(spacing: 8) {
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
            }

            VStack(alignment: .leading, spacing: 8) {
                Text("Add a custom board").font(.subheadline.weight(.semibold))
                HStack(spacing: 8) {
                    Picker("ATS", selection: $customATS) {
                        Text("Greenhouse (gh)").tag("gh")
                        Text("Lever (lv)").tag("lv")
                        Text("Ashby (ab)").tag("ab")
                        Text("SmartRecruiters (sr)").tag("sr")
                        Text("Rippling (rp)").tag("rp")
                        Text("Workable (wk)").tag("wk")
                    }
                    .labelsHidden()
                    .frame(width: 150)
                    TextField("Board token (e.g. stripe)", text: $customToken)
                        .textFieldStyle(.roundedBorder)
                    TextField("Company name", text: $customCompany)
                        .textFieldStyle(.roundedBorder)
                    Button("Add") {
                        let tok = customToken.trimmingCharacters(in: .whitespacesAndNewlines)
                        let co = customCompany.trimmingCharacters(in: .whitespacesAndNewlines)
                        Task { await addBoard(ats: customATS, token: tok, company: co.isEmpty ? tok : co) }
                    }
                    .disabled(boardBusy || customToken.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }

            if let boardsProblem {
                Text(boardsProblem).font(.caption).foregroundStyle(.red).textSelection(.enabled)
            }

            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text("Configured boards (\(boards.count))").font(.subheadline.weight(.semibold))
                    if boardsLoading { ProgressView().controlSize(.small) }
                }
                if boards.isEmpty {
                    Text("No boards configured yet.").font(.callout).foregroundStyle(.secondary)
                } else {
                    ForEach(boards) { b in
                        HStack {
                            Text(b.title).fontWeight(.medium)
                            Text("\(b.kind) · \(b.token)").font(.caption).foregroundStyle(.secondary)
                            Spacer()
                            Button("Remove") {
                                Task { await removeBoard(b) }
                            }
                            .controlSize(.small)
                            .disabled(boardBusy)
                        }
                        .padding(.vertical, 2)
                    }
                }
            }
        }
    }

    // MARK: - Step 2: Target summary & identifying-words guard

    private var targetSummaryStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Describe the roles you are looking for in non-identifying language. Vani checks this text against identifying-words.txt before sending it to any model.")
                .font(.callout).foregroundStyle(.secondary)

            VStack(alignment: .leading, spacing: 6) {
                HStack {
                    Text("Identifying-words guard").font(.subheadline.weight(.semibold))
                    Spacer()
                    if let s = savedSummary {
                        Label(s.identifyingWordsOK ? "Ready" : "Needs terms",
                              systemImage: s.identifyingWordsOK ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                            .font(.caption)
                            .foregroundStyle(s.identifyingWordsOK ? .green : .orange)
                    }
                }
                if let path = savedSummary?.identifyingWordsPath, !path.isEmpty {
                    Text(verbatim: path).font(.caption.monospaced()).foregroundStyle(.secondary).textSelection(.enabled)
                }
                Text("Enter one identifying term per line (your name, email, handles, employer names). Saved with 0600 permissions and never echoed or sent to models.")
                    .font(.caption).foregroundStyle(.secondary)
                TextEditor(text: $identifyingWordsDraft)
                    .font(.body)
                    .frame(height: 68)
                    .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
                HStack {
                    Spacer()
                    Button("Save identifying words") {
                        Task { await saveIdentifyingWords() }
                    }
                    .disabled(summaryBusy || identifyingWordsDraft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
            }

            VStack(alignment: .leading, spacing: 6) {
                Text("Target summary").font(.subheadline.weight(.semibold))
                TextEditor(text: $summaryText)
                    .font(.body)
                    .frame(height: 84)
                    .overlay(RoundedRectangle(cornerRadius: 6).strokeBorder(.separator))
                HStack {
                    if let maxBytes = savedSummary?.maxBytes {
                        Text("\(summaryText.utf8.count) of \(maxBytes) bytes")
                            .font(.caption)
                            .foregroundStyle(summaryText.utf8.count > maxBytes ? .red : .secondary)
                    }
                    Spacer()
                    Button("Save target summary") {
                        Task { await saveTargetSummary() }
                    }
                    .disabled(summaryBusy)
                }
            }

            if let summaryNotice {
                Text(summaryNotice).font(.caption).foregroundStyle(.green)
            }
            if let summaryProblem {
                Text(summaryProblem).font(.caption).foregroundStyle(.red).textSelection(.enabled)
            }
        }
    }

    // MARK: - Step 3: API key & schedule check

    private var apiKeyStep: some View {
        let dk = pipeline.status?.decisionKey
        let sched = pipeline.status?.schedule
        let service = dk?.service ?? "openrouter-api-key"
        let providerLabel = dk?.provider.map { $0.isEmpty ? "OpenRouter" : $0.capitalized } ?? "OpenRouter"

        return VStack(alignment: .leading, spacing: 14) {
            Text("Decision triage uses an API key stored in your macOS login Keychain (or environment variable). A --list-only verification run spends nothing and works even before a key is added.")
                .font(.callout).foregroundStyle(.secondary)

            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Text("\(providerLabel) API key").font(.subheadline.weight(.semibold))
                    Spacer()
                    let ready = dk?.ready == true
                    Label(ready ? "Ready" : "Not configured",
                          systemImage: ready ? "checkmark.circle.fill" : "exclamationmark.circle")
                        .font(.caption)
                        .foregroundStyle(ready ? .green : .orange)
                }
                if let reason = dk?.reason, dk?.ready != true {
                    Text(reason).font(.caption).foregroundStyle(.secondary)
                }
                HStack(spacing: 8) {
                    SecureField("Paste \(providerLabel) API key", text: $pastedKey)
                        .textFieldStyle(.roundedBorder)
                    Button("Save to Keychain") {
                        saveDecisionKey(service: service)
                    }
                    .disabled(keyBusy || pastedKey.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
                if let keySavedNotice {
                    Text(keySavedNotice).font(.caption).foregroundStyle(.green)
                }
                if let keyProblem {
                    Text(keyProblem).font(.caption).foregroundStyle(.red).textSelection(.enabled)
                }
            }

            Divider()

            VStack(alignment: .leading, spacing: 6) {
                Text("Daily schedule").font(.subheadline.weight(.semibold))
                if let sched, sched.ok {
                    Text("Daily at \(sched.dailyAt ?? "08:30") · Timezone: \(sched.timezone ?? TimeZone.current.identifier)")
                        .font(.callout)
                } else {
                    Text("Local timezone: \(TimeZone.current.identifier)")
                        .font(.callout).foregroundStyle(.secondary)
                }
                Text("You can adjust model providers and schedule settings anytime in Settings and Pipeline.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    // MARK: - Step 4: Verify fetch (--list-only)

    private var verifyFetchStep: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Run a zero-spend verification fetch (`vani run-once --list-only`) to confirm Vani can list postings from your configured boards without calling any paid model.")
                .font(.callout).foregroundStyle(.secondary)

            HStack(spacing: 12) {
                Button {
                    verificationStarted = true
                    Task {
                        await pipeline.startRun(ManualRunOptions(listOnly: true, noDigest: true), remember: false)
                    }
                } label: {
                    Label(pipeline.runInProgress ? "Fetching…" : "Run zero-spend test fetch", systemImage: "play.fill")
                }
                .buttonStyle(.borderedProminent)
                .disabled(boards.isEmpty || pipeline.runBlocker != nil)

                if pipeline.runInProgress || pipeline.startingRun {
                    ProgressView().controlSize(.small)
                }
            }

            if boards.isEmpty {
                Text("Add at least one board in Step 1 before running a verification fetch.")
                    .font(.caption).foregroundStyle(.orange)
            } else if let blocker = pipeline.runBlocker {
                Text(blocker).font(.caption).foregroundStyle(.secondary)
            }

            if let err = pipeline.runError {
                Text(err).font(.caption).foregroundStyle(.red).textSelection(.enabled)
            }

            if let last = pipeline.status?.lastRun, verificationStarted || last.state != .never {
                VStack(alignment: .leading, spacing: 4) {
                    Text("Latest run status").font(.subheadline.weight(.semibold))
                    Text(HomeOverview.runHeadline(last, now: Date())).font(.callout)
                    if let total = pipeline.status?.ledger.total, total > 0 {
                        Text("\(HomeOverview.count(total)) postings in ledger").font(.caption).foregroundStyle(.secondary)
                    }
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(.background.secondary, in: RoundedRectangle(cornerRadius: 8))
            }
        }
    }

    // MARK: - Actions (shared VaniApplyKit clients)

    private func loadBoards() async {
        boardsLoading = true
        boardsProblem = nil
        let client = model.jobsClient
        let result = await BlockingWork.run { try client.watchlist() }
        boardsLoading = false
        switch result {
        case let .success(list): boards = list
        case let .failure(err): boardsProblem = String(describing: err)
        }
    }

    private func addBoard(ats: String, token: String, company: String) async {
        boardBusy = true
        boardsProblem = nil
        let client = model.jobsClient
        let result = await BlockingWork.run { try client.addBoard(ats: ats, token: token, company: company, allowHost: true) }
        boardBusy = false
        switch result {
        case .success:
            customToken = ""
            customCompany = ""
            await loadBoards()
            await pipeline.refresh(interactive: false)
        case let .failure(err):
            boardsProblem = String(describing: err)
        }
    }

    private func removeBoard(_ b: WatchlistEntry) async {
        boardBusy = true
        boardsProblem = nil
        let client = model.jobsClient
        let result = await BlockingWork.run { try client.removeBoard(ats: b.ats, token: b.token) }
        boardBusy = false
        switch result {
        case .success:
            await loadBoards()
            await pipeline.refresh(interactive: false)
        case let .failure(err):
            boardsProblem = String(describing: err)
        }
    }

    private func loadSummary() async {
        summaryBusy = true
        summaryProblem = nil
        let client = model.targetSummaryClient
        let result = await BlockingWork.run { try client.load() }
        summaryBusy = false
        switch result {
        case let .success(s):
            savedSummary = s
            summaryText = s.text
        case let .failure(err):
            summaryProblem = String(describing: err)
        }
    }

    private func saveIdentifyingWords() async {
        summaryBusy = true
        summaryProblem = nil
        summaryNotice = nil
        let draft = identifyingWordsDraft
        let client = model.targetSummaryClient
        let result = await BlockingWork.run { try client.saveIdentifyingWords(draft) }
        summaryBusy = false
        switch result {
        case let .success(s):
            savedSummary = s
            identifyingWordsDraft = ""
            summaryNotice = "Saved identifying-words.txt (0600)."
        case let .failure(err):
            summaryProblem = String(describing: err)
        }
    }

    private func saveTargetSummary() async {
        summaryBusy = true
        summaryProblem = nil
        summaryNotice = nil
        let text = summaryText
        let client = model.targetSummaryClient
        let result = await BlockingWork.run { try client.save(text) }
        summaryBusy = false
        switch result {
        case let .success(s):
            savedSummary = s
            summaryText = s.text
            summaryNotice = "Saved target_summary."
            await pipeline.refresh(interactive: false)
        case let .failure(err):
            summaryProblem = String(describing: err)
        }
    }

    private func saveDecisionKey(service: String) {
        keyBusy = true
        keyProblem = nil
        keySavedNotice = nil
        let raw = pastedKey
        do {
            try keyStore.save(raw, service: service)
            pastedKey = ""
            keySavedNotice = "Saved key in login Keychain."
            Task { await pipeline.refresh(interactive: false) }
        } catch {
            keyProblem = String(describing: error)
        }
        keyBusy = false
    }
}
