import SwiftUI
import VaniApplyKit

/// Settings' model set-up: the decision model that triages postings, the language model that
/// drafts, any provider for either, a route per workflow, and the keys they need. Vani owns the
/// provider registry and writes the config (`vani config models`); the edits and what they save
/// are `ModelSettingsDraft`'s. A key goes to the login Keychain only and never through vani's
/// arguments, a file or a log.
struct ModelSettingsSection: View {
    private enum Sheet: Identifiable {
        case catalog(ModelChoices.LLMProvider, ModelSlot)
        case provider(ProviderDraft)

        var id: String {
            switch self {
            case let .catalog(p, slot): "catalog \(p.id) \(slot)"
            case let .provider(d): "provider \(d.editing ?? "")"
            }
        }
    }

    /// The field a model picked from a live list goes to.
    private enum ModelSlot: Hashable {
        case draft, triage, workflow(String)
    }

    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
    let client: ModelSwitchClient
    let catalog: ModelCatalogClient
    var keys: any ModelKeyStore = KeychainModelKeyStore()

    @State private var choices: ModelChoices?
    @State private var edits: ModelSettingsDraft?
    @State private var sheet: Sheet?
    @State private var showAllWorkflows = false
    @State private var busy = false
    @State private var savedNotice = false
    @State private var problem: UserFacingError?
    @State private var retryAction: (() -> Void)?
    @State private var pasted: [String: String] = [:]
    @State private var stored: [String: Bool] = [:]
    @State private var keyProblem: UserFacingError?

    var body: some View {
        Group {
            if let choices, let edits = Binding($edits) {
                decisionSection(choices, edits)
                languageSection(choices, edits)
                workflowSection(choices, edits)
                saveSection(edits.wrappedValue)
                providerSection(choices)
                keySection(choices)
            } else {
                Section("Models") {
                    if let problem {
                        InlineErrorBanner(error: problem, onRetry: retryAction ?? { load() }, onDismiss: clearProblem)
                    } else {
                        AccessibleSpinner("Loading model settings")
                    }
                }
            }
        }
        .task(id: client.configPath) { load() }
        .onChange(of: edits) { _, now in
            if now?.selection != nil { savedNotice = false }
        }
        .demoSurface("settings.models.catalog", item: sheetBinding { if case .catalog = $0 { true } else { false } }) {
            edits?.activeLLM.map { .catalog($0, .draft) }
        }
        .demoSurface("settings.models.provider", item: sheetBinding { if case .provider = $0 { true } else { false } }) {
            choices == nil ? nil : .provider(ProviderDraft())
        }
        .sheet(item: $sheet) { sheet in
            switch sheet {
            case let .catalog(provider, slot):
                ModelCatalogSheet(provider: provider, client: catalog) { use($0, from: provider.id, in: slot) }
            case let .provider(draft):
                ProviderEditorSheet(draft, existing: providerIDs, save: saveProvider)
            }
        }
    }

    /// The sheet shown, only while it is of one kind: the two kinds are two demo surfaces.
    private func sheetBinding(_ isKind: @escaping (Sheet) -> Bool) -> Binding<Sheet?> {
        Binding(get: { sheet.flatMap { isKind($0) ? $0 : nil } }, set: { sheet = $0 })
    }

    // MARK: sections

    private func decisionSection(_ c: ModelChoices, _ edits: Binding<ModelSettingsDraft>) -> some View {
        Section {
            Picker("Provider", selection: Binding(
                get: { edits.wrappedValue.decisionProvider },
                set: { edits.wrappedValue.chooseDecisionProvider($0) })) {
                ForEach(c.decision.choices) { Text($0.label).tag($0.id) }
            }
            .demoAnchor("settings.models")
            .demoChoice("settings.models.decision_provider", Binding(
                get: { edits.wrappedValue.decisionProvider },
                set: { edits.wrappedValue.chooseDecisionProvider($0) }),
                options: c.decision.choices.map { ($0.id, $0.id) })
            ModelIDField(title: "Model ID", id: edits.decisionModel)
                .demoText("settings.models.decision_model", edits.decisionModel)
        } header: {
            Text("Decision model")
        } footer: {
            caption("Answers each posting\u{2019}s triage questions. The drop floor was tuned on Liquid\u{2019}s probabilities, so check `vani eval` after changing it.")
        }
    }

    private func languageSection(_ c: ModelChoices, _ edits: Binding<ModelSettingsDraft>) -> some View {
        let provider = edits.wrappedValue.activeLLM
        return Section {
            Picker("Provider", selection: Binding(
                get: { edits.wrappedValue.llmProvider },
                set: { edits.wrappedValue.chooseLLMProvider($0) })) {
                if c.llm.provider.isEmpty { Text("Not set").tag("") }
                ForEach(c.llm.choices) { Text($0.label).tag($0.id) }
            }
            .demoChoice("settings.models.llm_provider", Binding(
                get: { edits.wrappedValue.llmProvider },
                set: { edits.wrappedValue.chooseLLMProvider($0) }),
                options: c.llm.choices.map { ($0.id, $0.id) })
            .demoChoice("settings.models.workflow_provider", workflowProvider(edits, c.workflows.first(where: \.primary)?.workflow),
                        options: [("default", "")] + (c.workflows.first(where: \.primary)?.choices ?? []).map { ($0.provider, $0.provider) })
            if let provider {
                ModelIDField(title: "Draft model ID", id: edits.draftModel, known: provider.models,
                             browse: { sheet = .catalog(provider, .draft) })
                    .demoText("settings.models.draft_model", edits.draftModel)
                ModelIDField(title: "Triage model ID", id: edits.triageModel, known: provider.models,
                             browse: { sheet = .catalog(provider, .triage) })
                    .demoText("settings.models.triage_model", edits.triageModel)
                LabeledContent("Price per 1M tokens") {
                    HStack(spacing: 6) {
                        priceField("Input price", text: edits.inputPrice, saved: price(edits.wrappedValue, provider, \.inputNanoUSD))
                            .demoNumber("settings.models.input_price", dollars(edits.inputPrice))
                        Text("in")
                        priceField("Output price", text: edits.outputPrice, saved: price(edits.wrappedValue, provider, \.outputNanoUSD))
                            .demoNumber("settings.models.output_price", dollars(edits.outputPrice))
                        Text("out")
                    }
                }
                if let notice = edits.wrappedValue.priceNotice { caption(notice) }
            }
        } header: {
            Text("Language model")
        } footer: {
            caption("Writes drafts, and re-reads postings the decision model was unsure about with the triage model.")
        }
    }

    /// The route of the first workflow listed, which is the row a demo sets.
    private func workflowProvider(_ edits: Binding<ModelSettingsDraft>, _ workflow: String?) -> Binding<String> {
        Binding(get: { workflow.map { edits.wrappedValue.workflow($0).provider } ?? "" },
                set: { if let workflow { edits.wrappedValue.chooseWorkflowProvider($0, for: workflow) } })
    }

    /// A price field's text as the number a demo sets.
    private func dollars(_ text: Binding<String>) -> Binding<Double> {
        Binding(get: { Double(text.wrappedValue) ?? 0 },
                set: { text.wrappedValue = $0 == $0.rounded() ? String(Int($0)) : String($0) })
    }

    private func priceField(_ label: String, text: Binding<String>, saved: Int64) -> some View {
        TextField(label, text: text, prompt: Text(verbatim: saved > 0 ? "$" + ModelPrice.dollarsPerMillion(saved) : "US$"))
            .labelsHidden()
            .textFieldStyle(.roundedBorder)
            .monospacedDigit()
            .scaledNumericFieldWidth(76)
            .accessibilityLabel("\(label), US dollars per million tokens")
    }

    /// The draft model's known price, else the provider's default.
    private func price(_ d: ModelSettingsDraft, _ p: ModelChoices.LLMProvider, _ field: KeyPath<ModelChoices.LLMModel, Int64>) -> Int64 {
        if let m = d.model(d.draftModel, provider: p.id), m[keyPath: field] > 0 { return m[keyPath: field] }
        return field == \.inputNanoUSD ? p.inputNanoUSD : p.outputNanoUSD
    }

    private func workflowSection(_ c: ModelChoices, _ edits: Binding<ModelSettingsDraft>) -> some View {
        Section {
            ForEach(c.workflows.filter(\.primary)) { workflowRow($0, c, edits) }
            let others = c.workflows.filter { !$0.primary }
            if !others.isEmpty {
                DisclosureGroup("Other workflows", isExpanded: $showAllWorkflows) {
                    ForEach(others) { workflowRow($0, c, edits) }
                }
                .demoToggle("settings.models.workflows_shown", $showAllWorkflows)
            }
        } header: {
            Text("Models per workflow")
        } footer: {
            caption("A workflow set to Default follows the models above.")
        }
    }

    @ViewBuilder
    private func workflowRow(_ wf: ModelChoices.WorkflowStatus, _ c: ModelChoices, _ edits: Binding<ModelSettingsDraft>) -> some View {
        let route = edits.wrappedValue.workflow(wf.workflow)
        Picker(wf.label, selection: Binding(
            get: { route.provider },
            set: { edits.wrappedValue.chooseWorkflowProvider($0, for: wf.workflow) })) {
            Text(wf.provider.isEmpty || wf.overridden ? "Default" : "Default (\(wf.model.isEmpty ? wf.provider : wf.model))").tag("")
            ForEach(wf.choices) { Text($0.label).tag($0.provider) }
        }
        if let choice = wf.choices.first(where: { $0.provider == route.provider }), choice.provider != "lappi" {
            // On a workflow that takes both kinds, "openrouter" is its decision model, which has no list.
            let listed = c.llm.choices.first { $0.id == choice.provider && ($0.id != "openrouter" || wf.workflowClass == "llm") }
            ModelIDField(title: "\(wf.label) model ID",
                         id: Binding(get: { route.model }, set: { edits.wrappedValue.setWorkflowModel($0, for: wf.workflow) }),
                         known: listed?.models ?? choice.models.filter { !$0.isEmpty }.map { ModelChoices.LLMModel(id: $0) },
                         browse: listed.map { p in { sheet = .catalog(p, .workflow(wf.workflow)) } })
        }
    }

    private func saveSection(_ edits: ModelSettingsDraft) -> some View {
        Section {
            HStack {
                if let issue = edits.problem {
                    Label(issue, systemImage: "exclamationmark.triangle").foregroundStyle(.secondary)
                } else if savedNotice {
                    Label("Saved. Used from the next run or draft; nothing to reinstall.", systemImage: "checkmark.circle")
                        .foregroundStyle(.secondary)
                }
                Spacer()
                Button("Reload", action: load).disabled(busy)
                Button("Save models", action: save).disabled(busy || edits.selection == nil)
                    .demoAction("settings.models.save", enabled: !busy && edits.selection != nil, save)
            }
            if let problem {
                InlineErrorBanner(error: problem, onRetry: problem.canRetry ? retryAction : nil, onDismiss: clearProblem)
            }
        }
    }

    private func providerSection(_ c: ModelChoices) -> some View {
        Section {
            ForEach(customProviders(c), id: \.id) { p in
                LabeledContent {
                    if let llm = p.llm {
                        Button("Edit\u{2026}") { sheet = .provider(ProviderDraft(llm)) }.disabled(busy)
                            .accessibilityLabel("Edit \(p.label)")
                    }
                    Button("Remove", role: .destructive) { confirmRemoveProvider(id: p.id, label: p.label) }.disabled(busy)
                        .accessibilityLabel("Remove \(p.label)")
                } label: {
                    Text(p.label)
                    Text(verbatim: p.address).font(.caption).foregroundStyle(.secondary)
                }
            }
            Button("Add Provider\u{2026}") { sheet = .provider(ProviderDraft()) }.disabled(busy)
        } header: {
            Text("Your providers")
        } footer: {
            caption("Any OpenAI-, Anthropic- or Gemini-compatible API, including a server on this Mac.")
        }
    }

    private func keySection(_ c: ModelChoices) -> some View {
        Section {
            ForEach(c.keyItems) { keyRow($0) }
            if let keyProblem {
                InlineErrorBanner(error: keyProblem, onDismiss: { self.keyProblem = nil })
            }
        } header: {
            Text("API keys")
        } footer: {
            caption("Kept in your login Keychain and handed only to the vani this app starts, in its environment. Claude\u{2019}s key stays with anthropic-account (the account picker above).")
        }
    }

    private func caption(_ text: LocalizedStringKey) -> some View {
        Text(text).font(.caption).foregroundStyle(.secondary)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func caption(_ text: String) -> some View { caption(LocalizedStringKey(text)) }

    private struct CustomProvider {
        var id: String, label: String, address: String
        /// Nil for a decisions-only provider.
        var llm: ModelChoices.LLMProvider?
    }

    private func customProviders(_ c: ModelChoices) -> [CustomProvider] {
        let llm = c.llm.choices.filter(\.custom).map { CustomProvider(id: $0.id, label: $0.label, address: $0.baseURL, llm: $0) }
        let builtin: Set<String> = ["openrouter", "subq", "gemini"]
        return llm + c.decision.choices.filter { !builtin.contains($0.id) }
            .map { CustomProvider(id: $0.id, label: $0.label, address: $0.host, llm: nil) }
    }

    private var providerIDs: [String] {
        guard let choices else { return [] }
        return choices.llm.choices.map(\.id) + choices.decision.choices.map(\.id)
    }

    @ViewBuilder
    private func keyRow(_ item: ModelKeyItem) -> some View {
        LabeledContent(item.title) {
            HStack(spacing: 8) {
                SecureField("Paste key", text: Binding(
                    get: { pasted[item.service] ?? "" },
                    set: { pasted[item.service] = $0 }))
                    .labelsHidden()
                    .textFieldStyle(.roundedBorder)
                    .frame(minWidth: 140, maxWidth: 280)
                    .accessibilityLabel("\(item.title), paste to replace")
                Button("Save") { saveKey(item) }
                    .disabled((pasted[item.service] ?? "").trimmingCharacters(in: .whitespacesAndNewlines).isEmpty)
                Button("Remove") { confirmRemoveKey(item) }
                    .disabled(stored[item.service] != true)
            }
        }
        Text(verbatim: "\(statusText(item.service)) \u{00B7} used by \(item.usedBy.joined(separator: ", "))")
            .font(.caption).foregroundStyle(.secondary)
    }

    private func statusText(_ service: String) -> String {
        switch stored[service] {
        case true?: "Saved in the Keychain"
        case false?: "Not set"
        case nil: "The Keychain could not say"
        }
    }

    // MARK: actions

    private func use(_ m: ModelChoices.LLMModel, from provider: String, in slot: ModelSlot) {
        edits?.remember(m, provider: provider)
        switch slot {
        case .draft: edits?.draftModel = m.id
        case .triage: edits?.triageModel = m.id
        case let .workflow(id): edits?.setWorkflowModel(m.id, for: id)
        }
    }

    private func clearProblem() {
        problem = nil
        retryAction = nil
    }

    private func show(_ c: ModelChoices) {
        choices = c
        edits = ModelSettingsDraft(c)
        clearProblem()
        refreshKeys(c)
    }

    private func refreshKeys(_ c: ModelChoices) {
        var out: [String: Bool] = [:]
        for item in c.keyItems { out[item.service] = keys.exists(service: item.service) }
        stored = out
    }

    private func run(_ op: @escaping @Sendable (ModelSwitchClient) throws -> ModelChoices,
                     retry: @escaping () -> Void, done: @escaping () -> Void = {}) {
        let client = client
        busy = true
        Task {
            let result = await BlockingWork.run { try op(client) }
            busy = false
            switch result {
            case let .success(c):
                show(c)
                done()
            case let .failure(err):
                problem = UserFacingErrorMapper.map(err)
                retryAction = retry
            }
        }
    }

    private func load() { run({ try $0.load() }, retry: { load() }) }

    private func save() {
        guard let s = edits?.selection else { return }
        run({ try $0.save(s) }, retry: { save() }, done: { savedNotice = true })
    }

    /// The provider first, then its key, so a refused provider leaves no stray Keychain item.
    /// Unsaved edits elsewhere in the section are kept.
    private func saveProvider(_ draft: ProviderDraft, key: String) async -> UserFacingError? {
        let client = client, spec = draft.spec
        let pastedKey = draft.needsKey && !key.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        // Before anything is saved: a key refused afterwards would leave the provider added and
        // this sheet unable to add it again.
        if pastedKey {
            do { _ = try Keychain.validatedModelKey(key) } catch { return UserFacingErrorMapper.map(error) }
        }
        busy = true
        defer { busy = false }
        switch await BlockingWork.run({ try client.saveProvider(spec) }) {
        case let .failure(err): return UserFacingErrorMapper.map(err)
        case let .success(c):
            let pending = edits
            show(c)
            if let pending { edits = pending.rebased(on: c) }
        }
        if pastedKey {
            do { try keys.save(key, service: draft.keychainService) } catch { return UserFacingErrorMapper.map(error) }
            if let choices { refreshKeys(choices) }
        }
        return nil
    }

    private func confirmRemoveProvider(id: String, label: String) {
        let request = DestructiveActionRequest(
            title: "Remove \(label)?",
            message: "This removes the provider and its saved models from the Vani config. Its key stays in the Keychain until you remove it.",
            confirmLabel: "Remove Provider"
        ) {
            removeProvider(id)
        }
        if let feedback { feedback.confirm(request) } else { removeProvider(id) }
    }

    private func removeProvider(_ id: String) {
        run({ try $0.removeProvider(id: id) }, retry: { removeProvider(id) })
    }

    private func saveKey(_ item: ModelKeyItem) {
        let raw = pasted[item.service] ?? ""
        do {
            try keys.save(raw, service: item.service)
            pasted[item.service] = ""
            keyProblem = nil
        } catch {
            keyProblem = UserFacingErrorMapper.map(error)
        }
        if let choices { refreshKeys(choices) }
    }

    private func confirmRemoveKey(_ item: ModelKeyItem) {
        let usedBy = item.usedBy.joined(separator: ", ")
        let message = usedBy.isEmpty
            ? "This deletes the saved key from your login Keychain until you paste a key again."
            : "This deletes the saved key from your login Keychain. \(usedBy) will stop working until you paste a key again."
        let request = DestructiveActionRequest(
            title: "Remove \(item.title)?",
            message: message,
            confirmLabel: "Remove Key"
        ) {
            removeKey(item)
        }
        if let feedback {
            feedback.confirm(request)
        } else {
            removeKey(item)
        }
    }

    private func removeKey(_ item: ModelKeyItem) {
        do {
            try keys.remove(service: item.service)
            keyProblem = nil
        } catch {
            keyProblem = UserFacingErrorMapper.map(error)
        }
        if let choices { refreshKeys(choices) }
    }
}
