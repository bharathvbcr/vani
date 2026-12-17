import SwiftUI
import VaniApplyKit

/// Settings' model switch: which decision model triages postings (Liquid over OpenRouter,
/// SubQ Snap, Gemini Decision) and which language model drafts and triages (Claude through
/// Manvi, or Google AI Studio), plus the keys they need, pasted into the login Keychain.
/// Vani owns the choices and writes the config (`vani config models`); a key goes to the
/// Keychain only and never through vani, a file or a log.
struct ModelSettingsSection: View {
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
    let client: ModelSwitchClient
    var keys: any ModelKeyStore = KeychainModelKeyStore()

    @State private var choices: ModelChoices?
    @State private var decision = ""
    @State private var llm = ""
    @State private var draftModel = ""
    @State private var triageModel = ""
    @State private var workflowProviders: [String: String] = [:]
    @State private var workflowModels: [String: String] = [:]
    @State private var showAllWorkflows = false
    @State private var busy = false
    @State private var problem: UserFacingError?
    @State private var retryAction: (() -> Void)?
    @State private var pasted: [String: String] = [:]
    @State private var stored: [String: Bool] = [:]
    @State private var keyProblem: UserFacingError?

    var body: some View {
        Section("Models") {
            if let choices {
                Picker("Decision model", selection: $decision) {
                    ForEach(choices.decision.choices) { c in
                        Text(verbatim: "\(c.label) \u{00B7} \(c.model)").tag(c.id)
                    }
                }
                Picker("Language model", selection: $llm) {
                    if choices.llm.provider.isEmpty { Text("Not set").tag("") }
                    ForEach(choices.llm.choices) { p in Text(p.label).tag(p.id) }
                }
                .onChange(of: llm) { _, id in pickModels(for: id) }
                if let p = choices.llm.choices.first(where: { $0.id == llm }) {
                    Picker("Drafts", selection: $draftModel) {
                        ForEach(p.models) { m in Text(m.label).tag(m.id) }
                    }
                    Picker("Triage", selection: $triageModel) {
                        ForEach(p.models) { m in Text(m.label).tag(m.id) }
                    }
                }

                let primaryWorkflows = choices.workflows.filter(\.primary)
                if !primaryWorkflows.isEmpty {
                    Divider()
                    Text("Autofill models").font(.subheadline.weight(.semibold))
                    ForEach(primaryWorkflows) { wf in
                        workflowRow(wf)
                    }
                }

                let otherWorkflows = choices.workflows.filter { !$0.primary }
                if !otherWorkflows.isEmpty {
                    DisclosureGroup("Per-workflow overrides", isExpanded: $showAllWorkflows) {
                        ForEach(otherWorkflows) { wf in
                            workflowRow(wf)
                        }
                    }
                }

                HStack {
                    Spacer()
                    Button("Reload", action: load).disabled(busy)
                    Button("Save models", action: save).disabled(busy || selection(choices) == nil)
                }
                if let problem {
                    InlineErrorBanner(
                        error: problem,
                        onRetry: problem.canRetry ? retryAction : nil,
                        onDismiss: {
                            self.problem = nil
                            self.retryAction = nil
                        }
                    )
                }
                Text("The decision model answers each posting's triage questions; the language model writes drafts and re-reads the postings the decision model was unsure about. Saved in the Vani config above, with each model's prices and the provider's host, in one write Vani checks first. Spend stays within decide.daily_usd (openrouter caps whichever decision model is chosen; llm caps the language model). Readings are filed under each model's own name, and the drop floor was tuned on Liquid: check `vani eval` after switching the decision model.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)

                ForEach(choices.keyItems) { item in keyRow(item) }
                if let keyProblem {
                    InlineErrorBanner(
                        error: keyProblem,
                        onDismiss: { self.keyProblem = nil }
                    )
                }
                Text("A pasted key is saved in your login Keychain for this Mac user and is handed only to the vani this app starts, in its environment. Claude's key stays with anthropic-account (the account picker above).")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            } else if let problem {
                InlineErrorBanner(
                    error: problem,
                    onRetry: retryAction ?? { load() },
                    onDismiss: {
                        self.problem = nil
                        self.retryAction = nil
                    }
                )
            } else {
                ProgressView().controlSize(.small)
            }
        }
        .task(id: client.configPath) { load() }
    }

    @ViewBuilder
    private func workflowRow(_ wf: ModelChoices.WorkflowStatus) -> some View {
        let provBinding = Binding<String>(
            get: { workflowProviders[wf.workflow] ?? "" },
            set: { newProv in
                workflowProviders[wf.workflow] = newProv
                if let ch = wf.choices.first(where: { $0.provider == newProv }) {
                    if !ch.models.contains(workflowModels[wf.workflow] ?? "") {
                        workflowModels[wf.workflow] = ch.defaultModel
                    }
                } else {
                    workflowModels[wf.workflow] = ""
                }
            }
        )
        let selectedProv = workflowProviders[wf.workflow] ?? ""
        Picker(wf.label, selection: provBinding) {
            let defLabel = wf.provider.isEmpty ? "Default (not set)" : "Default (\(wf.provider))"
            Text(defLabel).tag("")
            ForEach(wf.choices) { ch in
                let label = ch.defaultModel.isEmpty ? ch.label : "\(ch.label) \u{00B7} \(ch.defaultModel)"
                Text(verbatim: label).tag(ch.provider)
            }
        }
        if !selectedProv.isEmpty,
           let ch = wf.choices.first(where: { $0.provider == selectedProv }),
           ch.models.count > 1 {
            let modelBinding = Binding<String>(
                get: { workflowModels[wf.workflow] ?? ch.defaultModel },
                set: { workflowModels[wf.workflow] = $0 }
            )
            Picker("\(wf.label) model", selection: modelBinding) {
                ForEach(ch.models, id: \.self) { m in
                    Text(verbatim: m).tag(m)
                }
            }
        }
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

    /// The selection that differs from what is saved, or nil when nothing does.
    private func selection(_ c: ModelChoices) -> ModelSelection? {
        var s = ModelSelection()
        if !decision.isEmpty, decision != c.decision.provider { s.decisionProvider = decision }
        if !llm.isEmpty, llm != c.llm.provider || draftModel != c.llm.model || triageModel != c.llm.triageModel {
            s.llmProvider = llm
            s.model = draftModel
            s.triageModel = triageModel
        }
        for wf in c.workflows {
            let savedProv = wf.overridden ? wf.provider : ""
            let savedModel = wf.overridden ? wf.model : ""
            let curProv = workflowProviders[wf.workflow] ?? ""
            let curModel = workflowModels[wf.workflow] ?? ""
            if curProv != savedProv || (!curProv.isEmpty && curModel != savedModel) {
                if curProv.isEmpty {
                    s.workflows.append(WorkflowSelection(workflow: wf.workflow, clear: true))
                } else {
                    s.workflows.append(WorkflowSelection(workflow: wf.workflow, provider: curProv, model: curModel))
                }
            }
        }
        return s.isEmpty ? nil : s
    }

    /// Switching provider picks its first model for both roles, unless the saved ones are its.
    private func pickModels(for id: String) {
        guard let c = choices, let p = c.llm.choices.first(where: { $0.id == id }) else { return }
        let ids = p.models.map(\.id)
        if !ids.contains(draftModel) { draftModel = ids.contains(c.llm.model) ? c.llm.model : ids.first ?? "" }
        if !ids.contains(triageModel) { triageModel = ids.contains(c.llm.triageModel) ? c.llm.triageModel : draftModel }
    }

    private func show(_ c: ModelChoices) {
        choices = c
        decision = c.decision.provider
        llm = c.llm.provider
        draftModel = c.llm.model
        triageModel = c.llm.triageModel
        var provs: [String: String] = [:]
        var mods: [String: String] = [:]
        for wf in c.workflows {
            provs[wf.workflow] = wf.overridden ? wf.provider : ""
            mods[wf.workflow] = wf.overridden ? wf.model : ""
        }
        workflowProviders = provs
        workflowModels = mods
        problem = nil
        retryAction = nil
        refreshKeys(c)
    }

    private func refreshKeys(_ c: ModelChoices) {
        var out: [String: Bool] = [:]
        for item in c.keyItems { out[item.service] = keys.exists(service: item.service) }
        stored = out
    }

    @MainActor
    private func run(
        _ op: @escaping @Sendable (ModelSwitchClient) throws -> ModelChoices,
        retry: @escaping () -> Void
    ) {
        let client = client
        busy = true
        Task {
            let result = await BlockingWork.run { try op(client) }
            busy = false
            switch result {
            case let .success(c): show(c)
            case let .failure(err):
                problem = UserFacingErrorMapper.map(err)
                retryAction = retry
            }
        }
    }

    private func load() { run({ try $0.load() }, retry: { load() }) }

    private func save() {
        guard let c = choices, let s = selection(c) else { return }
        run({ try $0.save(s) }, retry: { save() })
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
