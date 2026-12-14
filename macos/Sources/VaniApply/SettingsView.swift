import AppKit
import SwiftUI
import UniformTypeIdentifiers
import VaniApplyKit

struct SettingsView: View {
    @Environment(AppModel.self) private var model
    @Environment(JobsModel.self) private var jobs
    @State private var newHost = ""
    @State private var importing = false
    @State private var pendingImport: AppModel.PendingImport?
    @State private var draftConfig = ""
    @State private var draftState = ""
    @State private var draftAccount = ""
    @State private var draftHalfLife = JobsClient.defaultHalfLifeDays
    @State private var accounts: [String] = []
    @State private var accountsProblem: String?
    @State private var notes = ""
    @State private var savedNotes: MotivationNotes?
    @State private var notesProblem: UserFacingError?
    @State private var notesBusy = false
    @State private var watchlist: [WatchlistEntry] = []
    @State private var watchlistLoading = false
    @State private var watchlistBusy = false
    @State private var watchlistProblem: String?
    @State private var newBoardATS = "gh"
    @State private var newBoardToken = ""
    @State private var newBoardCompany = ""
    @State private var targetSummaryText = ""
    @State private var savedTargetSummary: TargetSummary?
    @State private var identifyingWordsDraft = ""
    @State private var targetSummaryBusy = false
    @State private var targetSummaryProblem: String?
    @State private var targetSummaryNotice: String?
    @Environment(ExclusionsEditor.self) private var exclusions
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?

    private var editedDraftSettings: DraftSettings {
        DraftSettings(vaniConfig: draftConfig, vaniStateDir: draftState, anthropicAccount: draftAccount,
                      jobsHalfLifeDays: draftHalfLife == JobsClient.defaultHalfLifeDays ? nil : draftHalfLife)
    }

    /// The listed accounts, plus a saved one the registry no longer lists, so
    /// the picker always shows what is saved.
    private var accountChoices: [String] {
        accounts.contains(draftAccount) || draftAccount.isEmpty ? accounts : accounts + [draftAccount]
    }

    var body: some View {
        Form {
            Section("Self-identification") {
                Toggle("Save and fill voluntary self-identification answers", isOn: Binding(
                    get: { model.settings.captureSelfId },
                    set: { on in Task { await model.setCaptureSelfId(on) } }
                ))
                .disabled(model.storeError != nil)
                Text("Gender, race and ethnicity, veteran, disability and orientation questions. Off by default; shown masked in the list.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Sites where Vani Apply stays off") {
                ForEach(model.settings.disabledHosts, id: \.self) { host in
                    HStack {
                        Text(host)
                        Spacer()
                        Button("Remove") {
                            Task {
                                if await model.enable(host: host) {
                                    feedback?.showUndo(message: "Removed \u{201C}\(host)\u{201D} from disabled sites.") {
                                        await model.disable(host: host)
                                    }
                                }
                            }
                        }
                    }
                }
                HStack {
                    TextField("Hostname", text: $newHost, prompt: Text("jobs.example.com"))
                        .onSubmit(addHost)
                    Button("Add", action: addHost).disabled(newHost.isEmpty || model.storeError != nil)
                }
            }

            Section("Vani (Jobs and Claude drafting)") {
                PathRow(label: "Vani config", path: $draftConfig, directory: false)
                PathRow(label: "Vani state folder", path: $draftState, directory: true)
                Picker("Anthropic account", selection: $draftAccount) {
                    Text(accounts.first.map { "Default (\($0))" } ?? "Default").tag("")
                    ForEach(accountChoices, id: \.self) { Text($0).tag($0) }
                }
                if let accountsProblem {
                    Text(accountsProblem).font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                }
                LabeledContent("Freshness half-life") {
                    HStack(spacing: 8) {
                        TextField("Days", value: $draftHalfLife, format: .number)
                            .labelsHidden()
                            .multilineTextAlignment(.trailing)
                            .monospacedDigit()
                            .textFieldStyle(.roundedBorder)
                            .frame(width: 72)
                            .accessibilityLabel("Freshness half-life, days")
                        Text("days")
                        Stepper("Freshness half-life", value: $draftHalfLife, in: 1...JobsClient.maxHalfLifeDays, step: 1)
                            .labelsHidden()
                            .fixedSize()
                    }
                    .fixedSize(horizontal: true, vertical: false)
                }
                Text("Days of age that halve a job's freshness bonus in the Jobs priority. From 1 to \(Int(JobsClient.maxHalfLifeDays)) days. Vani's default is \(Int(JobsClient.defaultHalfLifeDays)). Display only: it reorders roles, never drops one.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                HStack {
                    Button("Start guided setup") { model.openOnboardingWizard() }
                    Spacer()
                    Button("Save") {
                        model.saveDraftSettings(editedDraftSettings)
                        jobs.reload()
                        loadNotes()
                        loadWatchlist()
                        loadTargetSummary()
                        Task { await exclusions.load() }
                    }
                        .disabled(editedDraftSettings == model.draftSettings)
                }
                Text("Jobs lists the roles in that state folder's ledger and keeps your saved, applied and hidden marks and notes beside it (marks/); it spends nothing. Drafts run Vani's `vani draft` with the model and daily spending cap in that config (llm.model, decide.daily_usd.llm), shared with the daily listings run. Empty means Vani's default in ~/Library/Application Support/Vani. When that config's llm.provider is anthropic, Vani starts through anthropic-account, which reads the chosen account's key (and its workspace id, if listed) from your login Keychain and ~/.anthropic-accounts; this app never sees the key. Default is the first account listed.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            ModelSettingsSection(client: model.draftSettings.modelSwitchClient(vaniBinary: model.vaniBinary))

            Section("Watchlist boards") {
                if watchlistLoading && watchlist.isEmpty {
                    ProgressView().controlSize(.small)
                } else if watchlist.isEmpty {
                    HStack {
                        Text("No boards configured yet.").font(.callout).foregroundStyle(.secondary)
                        Spacer()
                        Button("Start guided setup") { model.openOnboardingWizard(step: 0) }
                            .controlSize(.small)
                    }
                } else {
                    ForEach(watchlist) { board in
                        HStack {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(board.title).fontWeight(.medium)
                                Text("\(board.kind) · \(board.token)").font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                            Button("Remove") { removeWatchlistBoard(board) }
                                .disabled(watchlistBusy)
                        }
                    }
                }
                HStack(spacing: 8) {
                    Picker("ATS", selection: $newBoardATS) {
                        Text("Greenhouse (gh)").tag("gh")
                        Text("Lever (lv)").tag("lv")
                        Text("Ashby (ab)").tag("ab")
                        Text("SmartRecruiters (sr)").tag("sr")
                        Text("Rippling (rp)").tag("rp")
                        Text("Workable (wk)").tag("wk")
                    }
                    .labelsHidden()
                    .frame(width: 150)
                    TextField("Board token", text: $newBoardToken, prompt: Text("stripe"))
                        .textFieldStyle(.roundedBorder)
                    TextField("Company", text: $newBoardCompany, prompt: Text("Stripe"))
                        .textFieldStyle(.roundedBorder)
                    Button("Add", action: addWatchlistBoard)
                        .disabled(watchlistBusy || newBoardToken.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                    Button("Reload", action: loadWatchlist)
                        .disabled(watchlistBusy || watchlistLoading)
                }
                if let watchlistProblem {
                    Text(watchlistProblem).font(.caption).foregroundStyle(.red).textSelection(.enabled)
                }
                Text("Adds boards via `vani watchlist add --allow-host` using the same config as the guided setup wizard.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Target summary & identifying-words guard") {
                if let savedTargetSummary {
                    HStack {
                        Label(savedTargetSummary.identifyingWordsOK ? "identifying-words.txt ready" : "identifying-words.txt needs terms",
                              systemImage: savedTargetSummary.identifyingWordsOK ? "checkmark.circle.fill" : "exclamationmark.triangle.fill")
                            .font(.caption)
                            .foregroundStyle(savedTargetSummary.identifyingWordsOK ? .green : .orange)
                        Spacer()
                        if !savedTargetSummary.identifyingWordsPath.isEmpty {
                            Text(verbatim: savedTargetSummary.identifyingWordsPath)
                                .font(.caption.monospaced())
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                                .textSelection(.enabled)
                        }
                    }
                }
                AccessibleTextEditor("Target summary", text: $targetSummaryText)
                    .font(.body)
                    .frame(minHeight: 72)
                    .disabled(targetSummaryBusy || savedTargetSummary == nil)
                HStack {
                    if let savedTargetSummary {
                        Text("\(targetSummaryText.utf8.count) of \(savedTargetSummary.maxBytes) bytes")
                            .font(.caption)
                            .foregroundStyle(targetSummaryText.utf8.count > savedTargetSummary.maxBytes ? .red : .secondary)
                    }
                    Spacer()
                    Button("Reload", action: loadTargetSummary).disabled(targetSummaryBusy)
                    Button("Save summary", action: saveTargetSummary)
                        .disabled(targetSummaryBusy || savedTargetSummary == nil || targetSummaryText.trimmingCharacters(in: .whitespacesAndNewlines) == savedTargetSummary?.text)
                }
                Text("Update identifying-words.txt (one term per line; saved with 0600 permissions and never echoed or sent to models):")
                    .font(.caption).foregroundStyle(.secondary)
                AccessibleTextEditor("Identifying words", text: $identifyingWordsDraft)
                    .font(.body)
                    .frame(minHeight: 54)
                    .disabled(targetSummaryBusy)
                HStack {
                    Spacer()
                    Button("Save identifying words", action: saveIdentifyingWords)
                        .disabled(targetSummaryBusy || identifyingWordsDraft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                }
                if let targetSummaryNotice {
                    Text(targetSummaryNotice).font(.caption).foregroundStyle(.green)
                }
                if let targetSummaryProblem {
                    Text(targetSummaryProblem).font(.caption).foregroundStyle(.red).textSelection(.enabled)
                }
                Text("Saved as target_summary in the Vani config above via `vani config target-summary`, validated against identifying-words.txt before writing.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("What you care about (for \u{201C}Why this company?\u{201D} drafts)") {
                AccessibleTextEditor("Motivation notes", text: $notes)
                    .font(.body)
                    .frame(minHeight: 90)
                    .disabled(notesBusy || savedNotes == nil)
                HStack {
                    if let savedNotes {
                        Text("\(collapsedBytes(notes)) of \(savedNotes.maxBytes) bytes")
                            .font(.caption).foregroundStyle(collapsedBytes(notes) > savedNotes.maxBytes ? .red : .secondary)
                    }
                    Spacer()
                    Button("Reload", action: loadNotes).disabled(notesBusy)
                    Button("Save", action: saveNotes)
                        .disabled(notesBusy || savedNotes == nil || notes.trimmingCharacters(in: .whitespacesAndNewlines) == savedNotes?.text)
                }
                if let notesProblem {
                    InlineErrorBanner(
                        error: notesProblem,
                        onRetry: notesProblem.canRetry ? { loadNotes() } : nil,
                        onDismiss: { self.notesProblem = nil }
                    )
                }
                Text("Your own words on what you care about in your work and why. Drafts use them only for questions like \u{201C}Why <company>?\u{201D}, tying your reasons to what the posting says; the model is told not to add reasons you did not give. This text is sent to the model: do not put your name, contact details, location, work authorization, or names of people, employers or schools in it. Saved as motivation_notes in the Vani config above (saved settings), which Vani checks before it writes.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Exclude postings") {
                @Bindable var exclusions = exclusions
                let cap = exclusions.saved?.maxEntries
                let bytes = exclusions.saved?.maxEntryBytes
                Group {
                    ExclusionField(label: "Title words", prompt: "intern", entries: $exclusions.lists.titles, cap: cap, maxBytes: bytes,
                                   help: "Drops a role whose title contains one, as whole words: \u{201C}intern\u{201D} does not match \u{201C}Internal\u{201D} or \u{201C}Internship\u{201D}, so list each form.") { entry, index in
                        undoExclusionRemoval(entry: entry, at: index, label: "Title words", keyPath: \.titles)
                    }
                    ExclusionField(label: "Keep titles with", prompt: "internal tools", entries: $exclusions.lists.titleUnless, cap: cap, maxBytes: bytes,
                                   help: "Keeps a title a title word matched when it also contains one of these. Needs at least one title word.") { entry, index in
                        undoExclusionRemoval(entry: entry, at: index, label: "Keep titles with", keyPath: \.titleUnless)
                    }
                    ExclusionField(label: "Companies", prompt: "Exact company name", entries: $exclusions.lists.companies, cap: cap, maxBytes: bytes,
                                   help: "Drops a role at a company with exactly this name, ignoring case.") { entry, index in
                        undoExclusionRemoval(entry: entry, at: index, label: "Companies", keyPath: \.companies)
                    }
                    ExclusionField(label: "Locations", prompt: "China", entries: $exclusions.lists.locations, cap: cap, maxBytes: bytes,
                                   help: "Drops a role only when every place it lists is one of these; a role also open somewhere else is kept. \u{201C}remote\u{201D} drops roles that are only remote; a US state matches by code or name.") { entry, index in
                        undoExclusionRemoval(entry: entry, at: index, label: "Locations", keyPath: \.locations)
                    }
                    ExclusionField(label: "Only locations", prompt: "United States", entries: $exclusions.lists.onlyLocations, cap: cap, maxBytes: bytes,
                                   help: "When set, keeps a role only if some place it lists is one of these. A role that names no place is kept.") { entry, index in
                        undoExclusionRemoval(entry: entry, at: index, label: "Only locations", keyPath: \.onlyLocations)
                    }
                    ExclusionField(label: "Description phrases", prompt: "security clearance", entries: $exclusions.lists.descriptions,
                                   cap: exclusions.saved?.maxDescriptions, maxBytes: bytes,
                                   help: "Drops a role whose description contains one. The ledger records only that a phrase matched, never which.") { entry, index in
                        undoExclusionRemoval(entry: entry, at: index, label: "Description phrases", keyPath: \.descriptions)
                    }
                }
                .disabled(exclusions.saved == nil)
                HStack {
                    if exclusions.busy {
                        ProgressView().controlSize(.small)
                        Text("Saving…").font(.caption).foregroundStyle(.secondary)
                    } else if exclusions.unsaved {
                        Label("Not saved", systemImage: "exclamationmark.triangle").font(.caption).foregroundStyle(.red)
                    } else if exclusions.saved != nil {
                        Label("Saved", systemImage: "checkmark.circle").font(.caption).foregroundStyle(.secondary)
                    }
                    Spacer()
                    if exclusions.unsaved, !exclusions.busy {
                        Button("Undo Changes") { Task { await exclusions.load() } }
                        Button("Retry Save") { exclusions.retry() }
                    } else if exclusions.saved == nil, !exclusions.busy {
                        Button("Try Again") { Task { await exclusions.load() } }
                    }
                }
                if let problem = exclusions.problem {
                    Text(problem).font(.caption).foregroundStyle(.red).textSelection(.enabled)
                }
                Text("Type an entry and press Return; paste several lines to add each. Any case. Each change is saved at once, and Jobs hides the roles it matches; the next run drops them, and removing an entry brings its roles back. Roles you saved, applied to or hid are never dropped. The line under each list says how it matches. `vani prefilter --list` shows what the next run will do. Saved as exclude in the Vani config above.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Browser suggestions (Vani Apply agent)") {
                LabeledContent("Agent", value: model.agentSummary)
                HStack {
                    Spacer()
                    Button("Register again") { model.registerAgent(repair: true) }
                    Button("Open Login Items") { model.openLoginItems() }
                }
                Text("Suggest in the browser panel sends the page's new free-text questions (labels only) to the decision model, then has Claude draft the ones it reads as essays, using the config above. Visa, consent and self-identification questions never reach a model. Safari can only reach Vani through this agent.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Bank") {
                LabeledContent("Answers", value: "\(model.answers.count) · \(model.bankBytes / 1000) KB")
                LabeledContent("Revision", value: "\(model.snapshot.rev)")
                HStack {
                    Button("Export…", action: export)
                    Button("Import…") { importing = true }.disabled(model.storeError != nil)
                    if let dir = model.store?.directory {
                        Button("Show Store in Finder") { NSWorkspace.shared.activateFileViewerSelecting([dir]) }
                    }
                }
                if model.hasPreImportBackup {
                    HStack {
                        Label("Previous bank backup available.", systemImage: "clock.arrow.circlepath")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                        Spacer()
                        Button("Restore Previous Bank") {
                            Task { await model.restorePreImportBackup() }
                        }
                        .disabled(model.storeError != nil)
                    }
                }
                Text("Import replaces every answer with the file's, after the same checks capture applies (secret-looking answers are dropped). The bank is a private file in Vani Apply's App Group folder on this Mac; nothing is sent anywhere.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .formStyle(.grouped)
        .fileImporter(isPresented: $importing, allowedContentTypes: [.json]) { result in
            switch result {
            case let .success(url):
                Task { pendingImport = await model.prepareImport(from: url) }
            case let .failure(err):
                model.actionError = err.localizedDescription
            }
        }
        .confirmationDialog(
            pendingImport.map { "Replace \($0.currentAnswerCount) saved answer\($0.currentAnswerCount == 1 ? "" : "s")?" } ?? "",
            isPresented: Binding(get: { pendingImport != nil }, set: { if !$0 { pendingImport = nil } }),
            presenting: pendingImport
        ) { pending in
            Button("Replace Bank", role: .destructive) {
                pendingImport = nil
                Task { await model.commitImport(pending) }
            }
            Button("Cancel", role: .cancel) {
                pendingImport = nil
            }
        } message: { pending in
            Text(importConfirmationMessage(pending))
        }
        .navigationTitle("Settings")
        .onAppear {
            model.refreshDraftSettings()
            if let problem = model.draftSettingsProblem { model.actionError = problem }
            let s = model.draftSettings
            draftConfig = s.vaniConfig
            draftState = s.vaniStateDir
            draftAccount = s.anthropicAccount
            draftHalfLife = s.jobsHalfLifeDays ?? JobsClient.defaultHalfLifeDays
        }
        .task {
            loadNotes()
            loadWatchlist()
            loadTargetSummary()
            await exclusions.refresh()
            let listed = await model.anthropicAccounts()
            accounts = listed.names
            accountsProblem = listed.problem
        }
    }

    private struct PathRow: View {
        let label: String
        @Binding var path: String
        let directory: Bool

        var body: some View {
            LabeledContent(label) {
                HStack {
                    TextField(label, text: $path, prompt: Text("default"))
                        .labelsHidden()
                        .font(.body.monospaced())
                        .accessibilityLabel(label)
                    Button("Choose…") {
                        let panel = NSOpenPanel()
                        panel.canChooseFiles = !directory
                        panel.canChooseDirectories = directory
                        panel.allowsMultipleSelection = false
                        if !directory { panel.allowedContentTypes = [.json] }
                        if panel.runModal() == .OK, let url = panel.url { path = url.path }
                    }
                }
            }
        }
    }

    /// One exclusion list as removable chips, with a field that adds what is
    /// typed (or each pasted line) on Return, and its count against Vani's cap
    /// once Vani has replied.
    private struct ExclusionField: View {
        let label: String
        let prompt: String
        @Binding var entries: [String]
        let cap: Int?
        let maxBytes: Int?
        let help: String
        let onRemove: (String, Int) -> Void
        @State private var draft = ""
        @State private var refused: String?

        var body: some View {
            LabeledContent {
                VStack(alignment: .leading, spacing: 6) {
                    if !entries.isEmpty {
                        WrapLayout(spacing: 6) {
                            ForEach(entries, id: \.self) { entry in
                                chip(entry)
                            }
                        }
                    }
                    HStack {
                        TextField(label, text: $draft, prompt: Text(prompt))
                            .labelsHidden()
                            .accessibilityLabel("Add to \(label)")
                            .onSubmit(add)
                            .onChange(of: draft) { refused = nil }
                        Button("Add", action: add)
                            .disabled(draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                        if let cap {
                            Text("\(entries.count) of \(cap)").font(.caption).monospacedDigit()
                                .foregroundStyle(entries.count > cap ? .red : .secondary)
                        }
                    }
                    if let refused {
                        Text(refused).font(.caption).foregroundStyle(.red)
                    }
                    Text(help)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
            } label: {
                Text(label).help(help)
            }
        }

        private func chip(_ entry: String) -> some View {
            HStack(spacing: 4) {
                Text(verbatim: entry).lineLimit(1)
                Button {
                    let index = entries.firstIndex(of: entry) ?? entries.count
                    entries.removeAll { $0 == entry }
                    onRemove(entry, index)
                } label: {
                    Image(systemName: "xmark.circle.fill").foregroundStyle(.secondary)
                }
                .buttonStyle(.plain)
                .help("Remove \u{201C}\(entry)\u{201D}")
                .accessibilityLabel("Remove \(entry)")
            }
            .font(.callout)
            .padding(.leading, 8).padding(.trailing, 5).padding(.vertical, 3)
            .background(.quaternary, in: Capsule())
        }

        private func add() {
            refused = ExclusionLists.add(draft, to: &entries, cap: cap, maxBytes: maxBytes)
            if refused == nil { draft = "" }
        }
    }


    /// The size Vani measures: whitespace runs collapsed to one space.
    private func collapsedBytes(_ s: String) -> Int {
        s.split(whereSeparator: { $0.isWhitespace }).joined(separator: " ").utf8.count
    }

    private var notesClient: MotivationNotesClient {
        model.draftSettings.motivationNotesClient(vaniBinary: model.vaniBinary)
    }

    /// Runs `vani config motivation` off the main thread; the reply replaces
    /// the editor's text.
    @MainActor
    private func runNotes(_ op: @escaping @Sendable (MotivationNotesClient) throws -> MotivationNotes) {
        let client = notesClient
        notesBusy = true
        Task {
            let result = await BlockingWork.run { try op(client) }
            notesBusy = false
            switch result {
            case let .success(n):
                savedNotes = n
                notes = n.text
                notesProblem = nil
            case let .failure(err):
                notesProblem = UserFacingErrorMapper.map(err)
            }
        }
    }

    private func loadNotes() { runNotes { try $0.load() } }

    private func saveNotes() {
        let text = notes
        runNotes { try $0.save(text) }
    }

    private var targetSummaryClient: TargetSummaryClient {
        model.draftSettings.targetSummaryClient(vaniBinary: model.vaniBinary)
    }

    private var jobsClient: JobsClient {
        model.draftSettings.jobsClient(vaniBinary: model.vaniBinary)
    }

    @MainActor
    private func loadWatchlist() {
        let client = jobsClient
        watchlistLoading = true
        Task {
            let result = await BlockingWork.run { try client.watchlist() }
            watchlistLoading = false
            switch result {
            case let .success(entries):
                watchlist = entries
                watchlistProblem = nil
            case let .failure(err):
                watchlistProblem = String(describing: err)
            }
        }
    }

    @MainActor
    private func addWatchlistBoard() {
        let ats = newBoardATS
        let token = newBoardToken.trimmingCharacters(in: .whitespacesAndNewlines)
        let company = newBoardCompany.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !token.isEmpty else { return }
        let client = jobsClient
        watchlistBusy = true
        watchlistProblem = nil
        Task {
            let result = await BlockingWork.run {
                _ = try client.addBoard(ats: ats, token: token, company: company.isEmpty ? token : company, allowHost: true)
                return try client.watchlist()
            }
            watchlistBusy = false
            switch result {
            case let .success(entries):
                watchlist = entries
                newBoardToken = ""
                newBoardCompany = ""
                watchlistProblem = nil
            case let .failure(err):
                watchlistProblem = String(describing: err)
            }
        }
    }

    @MainActor
    private func removeWatchlistBoard(_ entry: WatchlistEntry) {
        let client = jobsClient
        watchlistBusy = true
        watchlistProblem = nil
        Task {
            let result = await BlockingWork.run {
                try client.removeBoard(ats: entry.ats, token: entry.token)
                return try client.watchlist()
            }
            watchlistBusy = false
            switch result {
            case let .success(entries):
                watchlist = entries
                watchlistProblem = nil
            case let .failure(err):
                watchlistProblem = String(describing: err)
            }
        }
    }

    @MainActor
    private func loadTargetSummary() {
        let client = targetSummaryClient
        targetSummaryBusy = true
        Task {
            let result = await BlockingWork.run { try client.load() }
            targetSummaryBusy = false
            switch result {
            case let .success(summary):
                savedTargetSummary = summary
                targetSummaryText = summary.text
                targetSummaryProblem = nil
            case let .failure(err):
                targetSummaryProblem = String(describing: err)
            }
        }
    }

    @MainActor
    private func saveTargetSummary() {
        let client = targetSummaryClient
        let text = targetSummaryText
        targetSummaryBusy = true
        targetSummaryNotice = nil
        Task {
            let result = await BlockingWork.run { try client.save(text) }
            targetSummaryBusy = false
            switch result {
            case let .success(summary):
                savedTargetSummary = summary
                targetSummaryText = summary.text
                targetSummaryProblem = nil
                targetSummaryNotice = "Saved target summary."
            case let .failure(err):
                targetSummaryProblem = String(describing: err)
            }
        }
    }

    @MainActor
    private func saveIdentifyingWords() {
        let client = targetSummaryClient
        let lines = identifyingWordsDraft
            .split(whereSeparator: { $0 == "," || $0.isNewline })
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
        guard !lines.isEmpty else { return }
        let payload = lines.joined(separator: "\n")
        targetSummaryBusy = true
        targetSummaryNotice = nil
        Task {
            let result = await BlockingWork.run { try client.saveIdentifyingWords(payload) }
            targetSummaryBusy = false
            switch result {
            case let .success(summary):
                savedTargetSummary = summary
                identifyingWordsDraft = ""
                targetSummaryProblem = nil
                targetSummaryNotice = "Saved identifying-words.txt (0600)."
            case let .failure(err):
                targetSummaryProblem = String(describing: err)
            }
        }
    }

    private func addHost() {
        let host = newHost
        Task { if await model.disable(host: host) { newHost = "" } }
    }

    private func undoExclusionRemoval(
        entry: String,
        at index: Int,
        label: String,
        keyPath: WritableKeyPath<ExclusionLists, [String]>
    ) {
        let exclusions = exclusions
        feedback?.showUndo(message: "Removed \u{201C}\(entry)\u{201D} from \(label).") {
            var list = exclusions.lists[keyPath: keyPath]
            let normalized = entry.lowercased().split(whereSeparator: \.isWhitespace).joined(separator: " ")
            let exists = list.contains {
                $0.lowercased().split(whereSeparator: \.isWhitespace).joined(separator: " ") == normalized
            }
            if !exists {
                let insertAt = min(index, list.count)
                list.insert(entry, at: insertAt)
                exclusions.lists[keyPath: keyPath] = list
            }
        }
    }

    private func importConfirmationMessage(_ pending: AppModel.PendingImport) -> String {
        let currentWord = pending.currentAnswerCount == 1 ? "answer" : "answers"
        let incomingWord = pending.incomingAnswerCount == 1 ? "answer" : "answers"
        var parts = [
            "“\(pending.fileName)” has \(pending.incomingAnswerCount) \(incomingWord) and will replace your \(pending.currentAnswerCount) current \(currentWord)."
        ]
        if pending.droppedSecretCount > 0 {
            let droppedWord = pending.droppedSecretCount == 1 ? "entry" : "entries"
            parts.append("\(pending.droppedSecretCount) secret-looking \(droppedWord) will be dropped.")
        }
        parts.append("A backup of your current bank will be saved automatically so you can restore it.")
        return parts.joined(separator: " ")
    }

    private func export() {
        guard let data = model.exportData() else { return }
        let panel = NSSavePanel()
        panel.allowedContentTypes = [.json]
        panel.nameFieldStringValue = "vani-answers.json"
        guard panel.runModal() == .OK, let url = panel.url else { return }
        do { try data.write(to: url, options: .atomic) } catch {
            let mapped = UserFacingErrorMapper.map(error)
            model.presentActionError(UserFacingError(
                message: "Export failed: \(mapped.message)",
                technicalDetail: mapped.technicalDetail,
                canRetry: mapped.canRetry,
                recoveryHint: mapped.recoveryHint
            ))
        }
    }
}
