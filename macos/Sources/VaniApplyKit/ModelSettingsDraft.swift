import Foundation

/// The edits in Settings > Models before they are saved: what the person chose, and the one
/// `ModelSelection` that turns the saved config into it.
public struct ModelSettingsDraft: Equatable, Sendable {
    public struct Workflow: Equatable, Sendable {
        /// Empty follows the default route.
        public var provider: String
        public var model: String
    }

    public private(set) var decisionProvider: String
    public private(set) var llmProvider: String
    public var draftModel: String
    public var triageModel: String
    /// US dollars per million tokens. Empty lets vani use the model's own price.
    public var inputPrice = ""
    public var outputPrice = ""
    /// Each decision provider's model id: switching between providers keeps every edit.
    private var decisionModels: [String: String]
    private var workflows: [String: Workflow]
    /// Models taken from a live list, by provider and id: saved with their prices and limits.
    private var picked: [String: [String: ModelChoices.LLMModel]] = [:]
    private let saved: ModelChoices

    public init(_ choices: ModelChoices) {
        saved = choices
        decisionProvider = choices.decision.provider
        decisionModels = Dictionary(choices.decision.choices.map { ($0.id, $0.model) }, uniquingKeysWith: { a, _ in a })
        // The configured model, also when it is empty: decide.openrouter_model "" is off.
        decisionModels[choices.decision.provider] = choices.decision.model
        llmProvider = choices.llm.provider
        draftModel = choices.llm.model
        triageModel = choices.llm.triageModel
        workflows = Dictionary(choices.workflows.map {
            ($0.workflow, $0.overridden ? Workflow(provider: $0.provider, model: $0.model) : Workflow(provider: "", model: ""))
        }, uniquingKeysWith: { a, _ in a })
    }

    /// These edits over a config that changed under them (a provider was added): what was edited
    /// is kept, and what was not shows the new config.
    public func rebased(on choices: ModelChoices) -> ModelSettingsDraft {
        var d = ModelSettingsDraft(choices)
        let before = ModelSettingsDraft(saved)
        if decisionProvider != before.decisionProvider { d.decisionProvider = decisionProvider }
        for (id, model) in decisionModels where model != before.decisionModels[id] { d.decisionModels[id] = model }
        if (llmProvider, draftModel, triageModel) != (before.llmProvider, before.draftModel, before.triageModel) {
            (d.llmProvider, d.draftModel, d.triageModel) = (llmProvider, draftModel, triageModel)
        }
        (d.inputPrice, d.outputPrice, d.picked) = (inputPrice, outputPrice, picked)
        for (id, route) in workflows where route != before.workflows[id] { d.workflows[id] = route }
        return d
    }

    // MARK: decision model

    public var decisionModel: String {
        get { decisionModels[decisionProvider] ?? "" }
        set { decisionModels[decisionProvider] = newValue }
    }

    public mutating func chooseDecisionProvider(_ id: String) { decisionProvider = id }

    // MARK: language model

    public var activeLLM: ModelChoices.LLMProvider? { saved.llm.choices.first { $0.id == llmProvider } }

    /// Switching provider brings that provider's own models, and a triage model that differs
    /// from the draft model when it has one (escalation needs two). Going back to the saved
    /// provider brings back what is saved.
    public mutating func chooseLLMProvider(_ id: String) {
        guard id != llmProvider else { return }
        llmProvider = id
        inputPrice = ""
        outputPrice = ""
        if id == saved.llm.provider {
            draftModel = saved.llm.model
            triageModel = saved.llm.triageModel
            return
        }
        guard let p = activeLLM else { return }
        draftModel = p.defaultModel.isEmpty ? (p.models.first?.id ?? "") : p.defaultModel
        triageModel = p.suggestedTriageModel(for: draftModel)
    }

    /// Remembers a model taken from provider `id`'s live list.
    public mutating func remember(_ model: ModelChoices.LLMModel, provider id: String) {
        picked[id, default: [:]][model.id] = model
    }

    /// What is known about a model: the live list's row, else the provider's saved entry.
    public func model(_ id: String, provider: String) -> ModelChoices.LLMModel? {
        let id = Self.trim(id)
        return picked[provider]?[id] ?? saved.llm.choices.first { $0.id == provider }?.models.first { $0.id == id }
    }

    /// Why the draft model needs a price, or nil when one is known or was typed.
    public var priceNotice: String? {
        guard let p = activeLLM, !Self.trim(draftModel).isEmpty else { return nil }
        if inputNanoUSD != nil, outputNanoUSD != nil { return nil }
        if let m = model(draftModel, provider: p.id), m.inputNanoUSD > 0, m.outputNanoUSD > 0 { return nil }
        if p.inputNanoUSD > 0, p.outputNanoUSD > 0 {
            return "No price is known for this model. It is metered at the provider's default until you set one."
        }
        if p.usesAnthropicAccount {
            return "No price is known for this model. It is metered at Claude's highest list price until you set one, so the daily cap can only stop early."
        }
        return nil
    }

    /// vani refuses a model it cannot meter: a provider of the person's own needs a price, its
    /// own or the model's, unless it runs on this Mac.
    private func lacksPrice(_ id: String, provider: String) -> Bool {
        guard let p = saved.llm.choices.first(where: { $0.id == provider }), p.custom, !p.usesAnthropicAccount,
              p.type != "anthropic", !p.isOnThisMac, p.inputNanoUSD == 0 || p.outputNanoUSD == 0 else { return false }
        guard let m = model(id, provider: provider) else { return true }
        return m.inputNanoUSD == 0 || m.outputNanoUSD == 0
    }

    private var inputNanoUSD: Int64? { ModelPrice.nanoUSD(dollarsPerMillion: inputPrice) }
    private var outputNanoUSD: Int64? { ModelPrice.nanoUSD(dollarsPerMillion: outputPrice) }

    // MARK: workflows

    public func workflow(_ id: String) -> Workflow { workflows[id] ?? Workflow(provider: "", model: "") }

    public mutating func chooseWorkflowProvider(_ provider: String, for id: String) {
        let choice = saved.workflows.first { $0.workflow == id }?.choices.first { $0.provider == provider }
        workflows[id] = Workflow(provider: provider, model: choice?.defaultModel ?? "")
    }

    public mutating func setWorkflowModel(_ model: String, for id: String) {
        workflows[id, default: Workflow(provider: "", model: "")].model = model
    }

    // MARK: saving

    /// The first thing that stops these edits from being saved, in words for the person.
    public var problem: String? {
        if !decisionProvider.isEmpty, decisionChanged, Self.trim(decisionModel).isEmpty { return "Enter the decision model's ID." }
        if !llmProvider.isEmpty, Self.trim(draftModel).isEmpty { return "Enter the draft model's ID." }
        for (name, text) in [("input", inputPrice), ("output", outputPrice)] where !Self.trim(text).isEmpty {
            if ModelPrice.nanoUSD(dollarsPerMillion: text) == nil { return "The \(name) price must be US dollars per 1M tokens, such as 4 or 0.25." }
        }
        let ids = [decisionModel, draftModel, triageModel] + workflows.values.map(\.model)
        if ids.contains(where: { Self.trim($0).contains(where: \.isWhitespace) }) { return "A model ID cannot contain spaces." }
        // What is already saved is metered as it was saved; only a change needs a price.
        if llmChanged, inputNanoUSD == nil || outputNanoUSD == nil,
           let id = [draftModel, triageModel].map(Self.trim).first(where: { !$0.isEmpty && lacksPrice($0, provider: llmProvider) }) {
            return "Enter the price of \(id) per 1M tokens, so the daily cap can measure it."
        }
        for w in saved.workflows {
            let now = workflow(w.workflow), id = Self.trim(now.model)
            if !id.isEmpty, now != Workflow(provider: w.provider, model: w.model), lacksPrice(id, provider: now.provider) {
                return "\(w.label): no price is known for \(id). Edit its provider under Your providers and enter one."
            }
        }
        return nil
    }

    private var llmChanged: Bool {
        llmProvider != saved.llm.provider || Self.trim(draftModel) != saved.llm.model || Self.trim(triageModel) != saved.llm.triageModel
    }

    private var decisionChanged: Bool {
        decisionProvider != saved.decision.provider || Self.trim(decisionModel) != saved.decision.model
    }

    /// What differs from the saved config, or nil when nothing does or `problem` says why not.
    public var selection: ModelSelection? {
        guard problem == nil else { return nil }
        var s = ModelSelection()
        if !decisionProvider.isEmpty, decisionChanged {
            if decisionProvider != saved.decision.provider { s.decisionProvider = decisionProvider }
            s.decisionModel = Self.trim(decisionModel)
        }
        let draft = Self.trim(draftModel), triage = Self.trim(triageModel)
        var used: [(provider: String, id: String)] = []
        if !llmProvider.isEmpty, llmChanged || inputNanoUSD != nil || outputNanoUSD != nil {
            s.llmProvider = llmProvider
            s.model = draft
            s.triageModel = triage
            s.inputNanoUSD = inputNanoUSD
            s.outputNanoUSD = outputNanoUSD
            used += [(llmProvider, draft), (llmProvider, triage)]
        }
        for w in saved.workflows {
            let now = workflow(w.workflow), model = Self.trim(now.model)
            if now.provider.isEmpty {
                if w.overridden { s.workflows.append(WorkflowSelection(workflow: w.workflow, clear: true)) }
            } else if !w.overridden || now.provider != w.provider || model != w.model {
                s.workflows.append(WorkflowSelection(workflow: w.workflow, provider: now.provider, model: model))
                used.append((now.provider, model))
            }
        }
        var seen = Set<String>()
        for u in used where seen.insert("\(u.provider)\n\(u.id)").inserted {
            if let m = picked[u.provider]?[u.id] { s.saveModels.append(SavedModel(provider: u.provider, model: m)) }
        }
        return s.isEmpty ? nil : s
    }

    private static func trim(_ s: String) -> String { s.trimmingCharacters(in: .whitespacesAndNewlines) }
}
