import AppKit
import SwiftUI
import UniformTypeIdentifiers
import VaniApplyKit

struct SettingsView: View {
    /// The policy generated from docs/privacy-data-flows.json (extension/test/privacy-drift.test.ts keeps them in step).
    static let privacyPolicyURL = URL(string: "https://github.com/bharathvbcr/vani/blob/main/PRIVACY.md")!
    @Environment(AppModel.self) private var model
    @Environment(JobsModel.self) private var jobs
    @State private var newHost = ""
    @State private var importing = false
    @State private var pendingImport: AppModel.PendingImport?
    @State private var includeContactsOnExport = false
    @State private var confirmClearBank = false
    @State private var draftConfig = ""
    @State private var draftState = ""
    @State private var draftConfigBookmark: Data?
    @State private var draftStateBookmark: Data?
    @State private var draftAccount = ""
    @State private var draftHalfLife = JobsClient.defaultHalfLifeDays
    @State private var accounts: [String] = []
    @State private var accountsProblem: String?
    @State private var notes = ""
    @State private var savedNotes: MotivationNotes?
    @State private var notesProblem: UserFacingError?
    @State private var notesBusy = false
    @State private var savingBundle = false
    @Environment(ExclusionsEditor.self) private var exclusions
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?

    private var editedDraftSettings: DraftSettings {
        DraftSettings(vaniConfig: draftConfig, vaniStateDir: draftState, anthropicAccount: draftAccount,
                      jobsHalfLifeDays: draftHalfLife == JobsClient.defaultHalfLifeDays ? nil : draftHalfLife,
                      vaniConfigBookmark: draftConfig.isEmpty ? nil : draftConfigBookmark,
                      vaniStateDirBookmark: draftState.isEmpty ? nil : draftStateBookmark)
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
                .demoAnchor("settings.self_id")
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
                .demoAnchor("settings.sites")
                .demoText("settings.sites.host", $newHost)
            }

            Section("Vani (Jobs and drafting)") {
                PathRow(label: "Vani config", path: $draftConfig, bookmark: $draftConfigBookmark, directory: false)
                    .demoAnchor("settings.vani")
                PathRow(label: "Vani state folder", path: $draftState, bookmark: $draftStateBookmark, directory: true)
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
                            .scaledNumericFieldWidth(72)
                            .accessibilityLabel("Freshness half-life, days")
                            .demoNumber("settings.vani.half_life", $draftHalfLife, in: 1...Double(JobsClient.maxHalfLifeDays))
                        Text("days")
                        Stepper("Freshness half-life", value: $draftHalfLife, in: 1...JobsClient.maxHalfLifeDays, step: 1)
                            .labelsHidden()
                            .fixedSize()
                            .accessibilityLabel("Freshness half-life")
                    }
                    .fixedSize(horizontal: true, vertical: false)
                }
                Text("Days of age that halve a job's freshness bonus in the Jobs priority. From 1 to \(Int(JobsClient.maxHalfLifeDays)) days. Vani's default is \(Int(JobsClient.defaultHalfLifeDays)). Display only: it reorders roles, never drops one.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                HStack {
                    Spacer()
                    Button("Save") {
                        model.saveDraftSettings(editedDraftSettings)
                        jobs.reload()
                        loadNotes()
                        Task { await exclusions.load() }
                    }
                        .disabled(editedDraftSettings == model.draftSettings)
                }
                Text("Jobs lists the roles in that state folder's ledger and keeps your saved, applied and hidden marks and notes beside it (marks/); it spends nothing. Drafts run Vani's `vani draft` with the model and daily spending cap in that config (llm.model, decide.daily_usd.llm), shared with the daily listings run. Empty means Vani's default in ~/Library/Application Support/Vani. When that config's llm.provider is anthropic, Vani starts through anthropic-account, which reads the chosen account's key (and its workspace id, if listed) from your login Keychain and ~/.anthropic-accounts; this app never sees the key. Default is the first account listed.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Guided setup") {
                Text("Boards, your target summary and the identifying terms it is checked against, and a zero-spend test fetch.")
                    .font(.caption).foregroundStyle(.secondary)
                Button("Open guided setup") { model.openOnboardingWizard() }
                    .demoAnchor("settings.guided")
            }

            ModelSettingsSection(client: model.draftSettings.modelSwitchClient(vaniBinary: model.vaniBinary),
                                 catalog: model.draftSettings.modelCatalogClient(vaniBinary: model.vaniBinary))

            Section("What you care about (for \u{201C}Why this company?\u{201D} drafts)") {
                AccessibleTextEditor("Motivation notes", text: $notes)
                    .font(.body)
                    .frame(minHeight: 90)
                    .disabled(notesBusy || savedNotes == nil)
                    .demoAnchor("settings.motivation")
                    .demoText("settings.motivation.notes", $notes)
                let byteCount = collapsedBytes(notes)
                let notesOverLimit = savedNotes.map { byteCount > $0.maxBytes } ?? false
                HStack {
                    if let savedNotes {
                        if notesOverLimit {
                            Label(
                                "\(byteCount) of \(savedNotes.maxBytes) bytes — over limit by \(byteCount - savedNotes.maxBytes) bytes. Shorten to save.",
                                systemImage: "exclamationmark.triangle.fill"
                            )
                            .font(.caption)
                            .foregroundStyle(.problem)
                            .fixedSize(horizontal: false, vertical: true)
                        } else {
                            Text("\(byteCount) of \(savedNotes.maxBytes) bytes")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                    Spacer()
                    Button("Reload", action: loadNotes).disabled(notesBusy)
                    Button("Save", action: saveNotes)
                        .disabled(notesBusy || savedNotes == nil || notesOverLimit || notes.trimmingCharacters(in: .whitespacesAndNewlines) == savedNotes?.text)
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
                .demoAnchor("settings.exclusions", group: true)
                HStack {
                    if exclusions.busy {
                        InlineLoadingStatus("Saving…", font: .caption)
                    } else if exclusions.unsaved {
                        Label("Not saved", systemImage: "exclamationmark.triangle").font(.caption).foregroundStyle(.problem)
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
                    InlineErrorBanner(message: problem, announce: false)
                }
                Text("Type an entry and press Return; paste several lines to add each. Any case. Each change is saved at once, and Jobs hides the roles it matches; the next run drops them, and removing an entry brings its roles back. Roles you saved, applied to or hid are never dropped. The line under each list says how it matches. `vani prefilter --list` shows what the next run will do. Saved as exclude in the Vani config above.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Browser suggestions (Vani Apply agent)") {
                LabeledContent("Agent", value: model.agentSummary).demoAnchor("settings.agent")
                HStack {
                    Spacer()
                    Button("Register again") { model.registerAgent(repair: true) }
                    Button("Open Login Items") { model.openLoginItems() }
                }
                Text("Suggest in the browser panel sends the page's new free-text questions (labels only) to the decision model, then has the configured language model draft the ones it reads as essays, using the config above. Visa, consent and self-identification questions never reach a model. Safari can only reach Vani through this agent.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Bank") {
                LabeledContent("Answers", value: "\(model.answers.count) · \(model.bankBytes / 1000) KB").demoAnchor("settings.bank")
                LabeledContent("Revision", value: "\(model.snapshot.rev)")
                Toggle("Include contact details in JSON export (from Jarvis)", isOn: $includeContactsOnExport)
                    .demoToggle("settings.bank.include_contacts", $includeContactsOnExport)
                HStack {
                    Button("Export…", action: export)
                        .demoAction("settings.bank.export", export)
                    Button("Export All Data…", action: exportAllData)
                    Button("Import…") { if External.mayPresent("import bank") { importing = true } }.disabled(model.storeError != nil)
                    if let dir = model.store?.directory {
                        Button("Show Store in Finder") { External.reveal([dir]) }
                    }
                }
                HStack {
                    Button("Clear Bank…", role: .destructive) { confirmClearBank = true }
                        .disabled(model.storeError != nil || model.answers.isEmpty)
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

            Section("Support & Diagnostics") {
                HStack {
                    Button("Support Guide") { External.open(SupportLinks.supportGuide) }
                    Button("Report a Bug…") { External.open(SupportLinks.reportBug) }
                    Button("Security Policy") { External.open(SupportLinks.securityPolicy) }
                    Spacer()
                    Button(savingBundle ? "Saving…" : "Save Diagnostic Bundle…") {
                        saveDiagnosticBundle(
                            model: model,
                            onStart: { savingBundle = true },
                            onFinish: { savingBundle = false }
                        )
                    }
                    .disabled(savingBundle)
                    .demoAction("settings.support.bundle", enabled: !savingBundle) {
                        saveDiagnosticBundle(
                            model: model,
                            onStart: { savingBundle = true },
                            onFinish: { savingBundle = false }
                        )
                    }
                }
                .demoAnchor("settings.support")
                Text("Save Diagnostic Bundle runs `vani support bundle` locally with zero network or model calls. Secrets, home paths, and identifying words are redacted, and if the identifying-words list is missing or has no terms, all free text is withheld. Job-site host and company names are included; answer banks, resumes, cover letters, vault secrets, private notes, and sponsorship readings are excluded.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Privacy & Legal") {
                LabeledContent("Privacy Policy") {
                    Link("PRIVACY.md on GitHub", destination: Self.privacyPolicyURL)
                }
                .demoAnchor("settings.privacy")
                LabeledContent("Disclosure version", value: "2026-12-21.1")
                Text("Saved answers (bank.json), diagnostic fill reports (fill-reports.jsonl) and the activity log (activity.jsonl) stay in this Mac's App Group folder (mode 0600, protected at rest by FileVault). Network traffic comes from the job-listing fetches you configure, from a listing crawl you start in the browser extension, and from AI features you invoke (drafting with your configured LLM provider, decision triage, and Claude Code, Antigravity or Manvi form review). Fill does not submit a form; a page is submitted only when you turn on \u{201C}Allow submit on this page\u{201D} and press Submit this page.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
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
        .demoSurface("settings.bank.clear", isPresented: $confirmClearBank)
        .confirmationDialog(
            "Clear all \(model.answers.count) saved answer\(model.answers.count == 1 ? "" : "s")?",
            isPresented: $confirmClearBank
        ) {
            Button("Clear Bank", role: .destructive) {
                Task { await model.clearBank() }
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("This deletes every saved answer from bank.json and bank.sqlite in Vani Apply's App Group folder. Settings are kept.")
        }
        .navigationTitle("Settings")
        .onAppear {
            model.refreshDraftSettings()
            if let problem = model.draftSettingsProblem { model.actionError = problem }
            let s = model.draftSettings
            draftConfig = s.vaniConfig
            draftState = s.vaniStateDir
            draftConfigBookmark = s.vaniConfigBookmark
            draftStateBookmark = s.vaniStateDirBookmark
            draftAccount = s.anthropicAccount
            draftHalfLife = s.jobsHalfLifeDays ?? JobsClient.defaultHalfLifeDays
        }
        .task {
            loadNotes()
            await exclusions.refresh()
            let listed = await model.anthropicAccounts()
            accounts = listed.names
            accountsProblem = listed.problem
        }
    }

    private struct PathRow: View {
        let label: String
        @Binding var path: String
        @Binding var bookmark: Data?
        let directory: Bool

        /// The path as it may be shown. Only an edit is written back, never the shortened form of what is there.
        private var shown: Binding<String> {
            Binding(get: { DemoMode.shown(path) }, set: { if $0 != DemoMode.shown(path) { path = $0 } })
        }

        var body: some View {
            LabeledContent(label) {
                HStack {
                    TextField(label, text: shown, prompt: Text("default"))
                        .labelsHidden()
                        .font(.body.monospaced())
                        .accessibilityLabel(label)
                        .onChange(of: path) { _, newValue in
                            if newValue.isEmpty { bookmark = nil }
                        }
                    Button("Choose…") {
                        guard External.mayPresent("choose \(directory ? "folder" : "file")") else { return }
                        let panel = NSOpenPanel()
                        panel.canChooseFiles = !directory
                        panel.canChooseDirectories = directory
                        panel.allowsMultipleSelection = false
                        if !directory { panel.allowedContentTypes = [.json] }
                        if panel.runModal() == .OK, let url = panel.url {
                            path = url.path
                            bookmark = try? SecurityScopedBookmarks.create(for: url)
                        }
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
                            if entries.count > cap {
                                Label(
                                    "\(entries.count) of \(cap) — over limit by \(entries.count - cap)",
                                    systemImage: "exclamationmark.triangle.fill"
                                )
                                .font(.caption)
                                .monospacedDigit()
                                .foregroundStyle(.problem)
                            } else {
                                Text("\(entries.count) of \(cap)").font(.caption).monospacedDigit()
                                    .foregroundStyle(.secondary)
                            }
                        }
                    }
                    if let refused {
                        InlineErrorBanner(message: refused) {
                            self.refused = nil
                        }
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
            HStack(spacing: 2) {
                Text(verbatim: entry).lineLimit(1)
                AccessibleIconButton(
                    "Remove \(entry)",
                    systemImage: "xmark.circle.fill",
                    help: "Remove \u{201C}\(entry)\u{201D}",
                    minHitTarget: CGSize(width: 24, height: 24)
                ) {
                    let index = entries.firstIndex(of: entry) ?? entries.count
                    entries.removeAll { $0 == entry }
                    onRemove(entry, index)
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
            }
            .font(.callout)
            .padding(.leading, 8).padding(.trailing, 2).padding(.vertical, 1)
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
        let includeContacts = includeContactsOnExport
        Task {
            guard let outcome = await model.exportData(includeContacts: includeContacts) else { return }
            guard let url = External.saveURL(name: "vani-answers.json", types: [.json]) else { return }
            do {
                try outcome.data.write(to: url, options: .atomic)
                try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
                if let warning = outcome.warning {
                    model.notice = "Exported \(url.lastPathComponent). \(warning)"
                } else {
                    model.notice = "Exported \(url.lastPathComponent)."
                }
            } catch {
                model.actionError = "Export failed: \(error)"
            }
        }
    }

    private func exportAllData() {
        guard let url = External.saveURL(name: "vani-backup.tar.gz", types: [.gzip]) else { return }
        Task { await model.exportAllData(to: url) }
    }
}
