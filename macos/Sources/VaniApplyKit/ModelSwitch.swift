import Foundation

/// Non-interactive credential or CLI readiness for one AI subsystem, as reported by
/// `vani config models` and `vani config check --json`. Never carries a secret value.
public struct AIReadiness: Decodable, Equatable, Sendable {
    public var configured: Bool
    public var ready: Bool
    public var status: String
    public var provider: String
    public var model: String
    public var source: String
    public var keyEnvs: [String]
    public var keychainService: String
    public var detail: String
    public var hint: String

    enum CodingKeys: String, CodingKey {
        case configured, ready, status, provider, model, source, detail, hint
        case keyEnvs = "key_envs"
        case keychainService = "keychain_service"
    }

    public init(
        configured: Bool,
        ready: Bool,
        status: String,
        provider: String = "",
        model: String = "",
        source: String = "",
        keyEnvs: [String] = [],
        keychainService: String = "",
        detail: String = "",
        hint: String = ""
    ) {
        self.configured = configured
        self.ready = ready
        self.status = status
        self.provider = provider
        self.model = model
        self.source = source
        self.keyEnvs = keyEnvs
        self.keychainService = keychainService
        self.detail = detail
        self.hint = hint
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        configured = try c.decodeIfPresent(Bool.self, forKey: .configured) ?? false
        ready = try c.decodeIfPresent(Bool.self, forKey: .ready) ?? false
        status = try c.decodeIfPresent(String.self, forKey: .status) ?? ""
        provider = try c.decodeIfPresent(String.self, forKey: .provider) ?? ""
        model = try c.decodeIfPresent(String.self, forKey: .model) ?? ""
        source = try c.decodeIfPresent(String.self, forKey: .source) ?? ""
        keyEnvs = try c.decodeIfPresent([String].self, forKey: .keyEnvs) ?? []
        keychainService = try c.decodeIfPresent(String.self, forKey: .keychainService) ?? ""
        detail = try c.decodeIfPresent(String.self, forKey: .detail) ?? ""
        hint = try c.decodeIfPresent(String.self, forKey: .hint) ?? ""
    }
}

/// Which decision model and which language model Vani uses, and every choice it offers, as
/// `vani config models` replies. Vani owns the provider tables, the prices and the write; the
/// app shows what it replies and saves a choice through it. Keys are never part of a reply.
public struct ModelChoices: Decodable, Equatable, Sendable {
    public var decision: Decision
    public var llm: LLM
    public var autofill: AIReadiness?
    public var workflows: [WorkflowStatus]
    /// Every key the config's workflows need, each once. Empty from an older vani.
    public var keyRoutes: [ModelKeyRoute]

    enum CodingKeys: String, CodingKey {
        case decision, llm, autofill, workflows
        case keyRoutes = "keys"
    }

    private struct WireKeyRoute: Decodable { let service: String, env: String }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        decision = try c.decode(Decision.self, forKey: .decision)
        llm = try c.decode(LLM.self, forKey: .llm)
        autofill = try c.decodeIfPresent(AIReadiness.self, forKey: .autofill)
        workflows = try c.decodeIfPresent([WorkflowStatus].self, forKey: .workflows) ?? []
        keyRoutes = (try c.decodeIfPresent([WireKeyRoute].self, forKey: .keyRoutes) ?? [])
            .map { ModelKeyRoute(service: $0.service, envVar: $0.env) }
    }

    public init(decision: Decision, llm: LLM, workflows: [WorkflowStatus] = []) {
        self.decision = decision
        self.llm = llm
        self.workflows = workflows
        keyRoutes = []
    }

    public struct WorkflowStatus: Decodable, Equatable, Sendable, Identifiable {
        public var workflow: String
        public var label: String
        public var workflowClass: String
        public var primary: Bool
        public var provider: String
        public var model: String
        public var backendKind: String
        public var source: String
        public var overridden: Bool
        public var keyEnv: String
        public var keychainService: String
        public var choices: [WorkflowChoice]

        public var id: String { workflow }

        enum CodingKeys: String, CodingKey {
            case workflow, label, primary, provider, model, source, overridden, choices
            case workflowClass = "class"
            case backendKind = "backend_kind"
            case keyEnv = "key_env"
            case keychainService = "keychain_service"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            workflow = try c.decode(String.self, forKey: .workflow)
            label = try c.decode(String.self, forKey: .label)
            workflowClass = try c.decode(String.self, forKey: .workflowClass)
            primary = try c.decodeIfPresent(Bool.self, forKey: .primary) ?? false
            provider = try c.decodeIfPresent(String.self, forKey: .provider) ?? ""
            model = try c.decodeIfPresent(String.self, forKey: .model) ?? ""
            backendKind = try c.decodeIfPresent(String.self, forKey: .backendKind) ?? ""
            source = try c.decodeIfPresent(String.self, forKey: .source) ?? ""
            overridden = try c.decodeIfPresent(Bool.self, forKey: .overridden) ?? false
            keyEnv = try c.decodeIfPresent(String.self, forKey: .keyEnv) ?? ""
            keychainService = try c.decodeIfPresent(String.self, forKey: .keychainService) ?? ""
            choices = try c.decodeIfPresent([WorkflowChoice].self, forKey: .choices) ?? []
        }
    }

    public struct WorkflowChoice: Decodable, Equatable, Sendable, Identifiable {
        public var provider: String
        public var label: String
        public var defaultModel: String
        public var models: [String]
        public var keychainService: String

        public var id: String { provider }

        enum CodingKeys: String, CodingKey {
            case provider, label, models
            case defaultModel = "default_model"
            case keychainService = "keychain_service"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            provider = try c.decode(String.self, forKey: .provider)
            label = try c.decode(String.self, forKey: .label)
            defaultModel = try c.decodeIfPresent(String.self, forKey: .defaultModel) ?? ""
            models = try c.decodeIfPresent([String].self, forKey: .models) ?? []
            keychainService = try c.decodeIfPresent(String.self, forKey: .keychainService) ?? ""
        }
    }

    public struct Decision: Decodable, Equatable, Sendable {
        public var provider: String
        public var model: String
        public var choices: [DecisionChoice]
        public var readiness: AIReadiness?

        enum CodingKeys: String, CodingKey {
            case provider, model, choices, readiness
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            provider = try c.decode(String.self, forKey: .provider)
            model = try c.decode(String.self, forKey: .model)
            choices = try c.decode([DecisionChoice].self, forKey: .choices)
            readiness = try c.decodeIfPresent(AIReadiness.self, forKey: .readiness)
        }
    }

    public struct DecisionChoice: Decodable, Equatable, Sendable, Identifiable {
        public var id: String
        public var label: String
        public var model: String
        public var host: String
        public var keychainService: String
        public var keyEnvs: [String]

        enum CodingKeys: String, CodingKey {
            case id, label, model, host
            case keychainService = "keychain_service"
            case keyEnvs = "key_envs"
        }
    }

    public struct LLM: Decodable, Equatable, Sendable {
        public var provider: String
        public var model: String
        public var triageModel: String
        public var inputNanoUSD: Int64
        public var outputNanoUSD: Int64
        public var choices: [LLMProvider]
        public var readiness: AIReadiness?

        enum CodingKeys: String, CodingKey {
            case provider, model, choices, readiness
            case triageModel = "triage_model"
            case inputNanoUSD = "input_nano_usd_per_token"
            case outputNanoUSD = "output_nano_usd_per_token"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            provider = try c.decode(String.self, forKey: .provider)
            model = try c.decode(String.self, forKey: .model)
            triageModel = try c.decode(String.self, forKey: .triageModel)
            inputNanoUSD = try c.decodeIfPresent(Int64.self, forKey: .inputNanoUSD) ?? 0
            outputNanoUSD = try c.decodeIfPresent(Int64.self, forKey: .outputNanoUSD) ?? 0
            choices = try c.decode([LLMProvider].self, forKey: .choices)
            readiness = try c.decodeIfPresent(AIReadiness.self, forKey: .readiness)
        }
    }

    public struct LLMProvider: Decodable, Equatable, Sendable, Identifiable {
        public var id: String
        public var label: String
        /// Protocol type ("anthropic", "gemini", "openai_compat").
        public var type: String
        /// Custom or OpenAI-compatible API root URL, when applicable.
        public var baseURL: String
        /// Empty for Claude, whose key anthropic-account supplies.
        public var keychainService: String
        public var keyEnvs: [String]
        public var defaultModel: String
        public var defaultTriageModel: String
        public var inputNanoUSD: Int64
        public var outputNanoUSD: Int64
        public var custom: Bool
        public var models: [LLMModel]

        enum CodingKeys: String, CodingKey {
            case id, label, type, custom, models
            case baseURL = "base_url"
            case keychainService = "keychain_service"
            case keyEnvs = "key_envs"
            case defaultModel = "default_model"
            case defaultTriageModel = "default_triage_model"
            case inputNanoUSD = "input_nano_usd_per_token"
            case outputNanoUSD = "output_nano_usd_per_token"
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            label = try c.decode(String.self, forKey: .label)
            type = try c.decodeIfPresent(String.self, forKey: .type) ?? ""
            baseURL = try c.decodeIfPresent(String.self, forKey: .baseURL) ?? ""
            keychainService = try c.decodeIfPresent(String.self, forKey: .keychainService) ?? ""
            keyEnvs = try c.decodeIfPresent([String].self, forKey: .keyEnvs) ?? []
            defaultModel = try c.decodeIfPresent(String.self, forKey: .defaultModel) ?? ""
            defaultTriageModel = try c.decodeIfPresent(String.self, forKey: .defaultTriageModel) ?? ""
            inputNanoUSD = try c.decodeIfPresent(Int64.self, forKey: .inputNanoUSD) ?? 0
            outputNanoUSD = try c.decodeIfPresent(Int64.self, forKey: .outputNanoUSD) ?? 0
            custom = try c.decodeIfPresent(Bool.self, forKey: .custom) ?? false
            models = try c.decodeIfPresent([LLMModel].self, forKey: .models) ?? []
        }

        /// The provider runs on this Mac, so its calls cost nothing.
        public var isOnThisMac: Bool {
            guard let host = URL(string: baseURL)?.host()?.lowercased() else { return false }
            return host == "localhost" || host == "::1" || host.hasPrefix("127.")
        }

        /// The default triage model to assign when switching to this provider:
        /// prefers `defaultTriageModel` when distinct from `draft`, otherwise any
        /// distinct preset model, falling back to `draft`.
        public func suggestedTriageModel(for draft: String) -> String {
            if !defaultTriageModel.isEmpty, defaultTriageModel != draft {
                return defaultTriageModel
            }
            if let distinct = models.first(where: { !$0.id.isEmpty && $0.id != draft }) {
                return distinct.id
            }
            return draft
        }
    }

    /// One model, as a preset, a saved entry or a row of a live list. A zero price or limit,
    /// or an empty list, is "not stated".
    public struct LLMModel: Codable, Equatable, Sendable, Identifiable {
        public var id: String
        public var label: String
        public var inputNanoUSD: Int64
        public var outputNanoUSD: Int64
        public var contextWindow: Int
        public var maxOutputTokens: Int
        public var effortLevels: [String]

        /// The label, or the id when there is none.
        public var name: String { label.isEmpty ? id : label }

        enum CodingKeys: String, CodingKey {
            case id, label
            case inputNanoUSD = "input_nano_usd_per_token"
            case outputNanoUSD = "output_nano_usd_per_token"
            case contextWindow = "context_window"
            case maxOutputTokens = "max_output_tokens"
            case effortLevels = "effort_levels"
        }

        public init(id: String, label: String = "", inputNanoUSD: Int64 = 0, outputNanoUSD: Int64 = 0,
                    contextWindow: Int = 0, maxOutputTokens: Int = 0, effortLevels: [String] = []) {
            self.id = id
            self.label = label
            self.inputNanoUSD = inputNanoUSD
            self.outputNanoUSD = outputNanoUSD
            self.contextWindow = contextWindow
            self.maxOutputTokens = maxOutputTokens
            self.effortLevels = effortLevels
        }

        public init(from decoder: Decoder) throws {
            let c = try decoder.container(keyedBy: CodingKeys.self)
            id = try c.decode(String.self, forKey: .id)
            label = try c.decodeIfPresent(String.self, forKey: .label) ?? ""
            inputNanoUSD = try c.decodeIfPresent(Int64.self, forKey: .inputNanoUSD) ?? 0
            outputNanoUSD = try c.decodeIfPresent(Int64.self, forKey: .outputNanoUSD) ?? 0
            contextWindow = try c.decodeIfPresent(Int.self, forKey: .contextWindow) ?? 0
            maxOutputTokens = try c.decodeIfPresent(Int.self, forKey: .maxOutputTokens) ?? 0
            effortLevels = try c.decodeIfPresent([String].self, forKey: .effortLevels) ?? []
        }
    }

    /// The model keys Settings lets the user paste: each Keychain item once, with what uses it.
    public var keyItems: [ModelKeyItem] {
        var out: [ModelKeyItem] = []
        func add(_ service: String, _ label: String) {
            guard !service.isEmpty else { return }
            if let i = out.firstIndex(where: { $0.service == service }) {
                if !out[i].usedBy.contains(label) { out[i].usedBy.append(label) }
            } else {
                out.append(ModelKeyItem(service: service, usedBy: [label]))
            }
        }
        for d in decision.choices { add(d.keychainService, d.label) }
        for l in llm.choices { add(l.keychainService, l.label) }
        for w in workflows where !w.keychainService.isEmpty {
            add(w.keychainService, w.label)
        }
        return out
    }

    /// The configured decision provider entry from `vani config models`, if listed.
    public var activeDecisionChoice: DecisionChoice? {
        decision.choices.first { $0.id == decision.provider }
    }

    /// The configured LLM provider entry from `vani config models`, if listed.
    public var activeLLMProvider: LLMProvider? {
        llm.choices.first { $0.id == llm.provider }
    }

    /// Keychain item and environment variable for the active decision provider, falling back
    /// to OpenRouter when the provider is unknown so `vani` can report its own config error.
    public var decisionKeyRoute: ModelKeyRoute {
        if let choice = activeDecisionChoice, !choice.keychainService.isEmpty,
           let envVar = choice.keyEnvs.first, !envVar.isEmpty {
            return ModelKeyRoute(service: choice.keychainService, envVar: envVar)
        }
        return ModelSwitchClient.fallbackDecisionKeyRoute
    }

    /// Keychain item and environment variable for the active LLM provider, or nil when the
    /// provider does not read a login Keychain item directly (e.g. anthropic-account or unset).
    public var llmKeyRoute: ModelKeyRoute? {
        guard let provider = activeLLMProvider, !provider.keychainService.isEmpty,
              let envVar = provider.keyEnvs.first, !envVar.isEmpty else {
            return nil
        }
        return ModelKeyRoute(service: provider.keychainService, envVar: envVar)
    }
}

/// One login Keychain item a model key is pasted into.
public struct ModelKeyItem: Equatable, Sendable, Identifiable {
    public var service: String
    /// The choices that read this key ("SubQ Snap", "Google AI Studio", ...).
    public var usedBy: [String]
    public var id: String { service }

    /// The name Settings shows for the key.
    public var title: String {
        switch service {
        case Keychain.openRouterService: "OpenRouter API key"
        case Keychain.subqService: "SubQ API key"
        case Keychain.geminiService: "Google AI Studio API key"
        default: usedBy.first.map { "\($0) API key" } ?? service
        }
    }
}

/// One per-workflow model routing change for `vani config models --set --workflow`.
public struct WorkflowSelection: Equatable, Sendable {
    public var workflow: String
    public var provider: String
    public var model: String
    public var clear: Bool

    public init(workflow: String, provider: String = "", model: String = "", clear: Bool = false) {
        self.workflow = workflow
        self.provider = provider
        self.model = model
        self.clear = clear
    }

    /// The value passed to `--workflow`.
    public var flagValue: String {
        if clear || provider.isEmpty {
            return "\(workflow)=default"
        }
        if model.isEmpty {
            return "\(workflow)=\(provider)"
        }
        return "\(workflow)=\(provider):\(model)"
    }
}

/// A model entry kept under a provider (`--save-model`), so it is offered from then on.
public struct SavedModel: Encodable, Equatable, Sendable {
    public var provider: String
    public var model: ModelChoices.LLMModel

    public init(provider: String, model: ModelChoices.LLMModel) {
        self.provider = provider
        self.model = model
    }

    private enum CodingKeys: String, CodingKey { case provider }

    public func encode(to encoder: Encoder) throws {
        try model.encode(to: encoder)
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(provider, forKey: .provider)
    }

    /// The value passed to `--save-model`: one JSON object, keys sorted.
    var flagValue: String {
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return (try? encoder.encode(self)).map { String(decoding: $0, as: UTF8.self) } ?? ""
    }
}

/// What the switch saves: an empty field leaves that part of the config as it is.
public struct ModelSelection: Equatable, Sendable {
    public var decisionProvider: String
    /// The model id for `decisionProvider`, or for the configured provider when that is empty.
    public var decisionModel: String
    public var saveModels: [SavedModel]
    public var llmProvider: String
    public var model: String
    public var triageModel: String
    public var inputNanoUSD: Int64?
    public var outputNanoUSD: Int64?
    public var workflows: [WorkflowSelection]

    public init(
        decisionProvider: String = "",
        decisionModel: String = "",
        saveModels: [SavedModel] = [],
        llmProvider: String = "",
        model: String = "",
        triageModel: String = "",
        inputNanoUSD: Int64? = nil,
        outputNanoUSD: Int64? = nil,
        workflows: [WorkflowSelection] = []
    ) {
        self.decisionProvider = decisionProvider
        self.decisionModel = decisionModel
        self.saveModels = saveModels
        self.llmProvider = llmProvider
        self.model = model
        self.triageModel = triageModel
        self.inputNanoUSD = inputNanoUSD
        self.outputNanoUSD = outputNanoUSD
        self.workflows = workflows
    }

    public var isEmpty: Bool {
        decisionProvider.isEmpty && decisionModel.isEmpty && llmProvider.isEmpty && workflows.isEmpty && saveModels.isEmpty
    }

    /// `vani config models --set` arguments for this selection.
    public var arguments: [String] {
        var args = ["config", "models", "--set"]
        for m in saveModels { args += ["--save-model", m.flagValue] }
        if !decisionProvider.isEmpty { args += ["--decision", decisionProvider] }
        if !decisionModel.isEmpty { args += ["--decision-model", decisionModel] }
        if !llmProvider.isEmpty {
            args += ["--llm", llmProvider, "--model", model]
            if !triageModel.isEmpty, triageModel != model { args += ["--triage-model", triageModel] }
            if let inputNanoUSD, inputNanoUSD > 0 { args += ["--input-price", String(inputNanoUSD)] }
            if let outputNanoUSD, outputNanoUSD > 0 { args += ["--output-price", String(outputNanoUSD)] }
        }
        for w in workflows {
            args += ["--workflow", w.flagValue]
        }
        return args
    }
}

/// A custom OpenAI-compatible (or other) provider entry saved via `vani config models --add-provider`.
/// Carries only metadata (env var name or Keychain service name), never a secret value.
public struct CustomProviderSpec: Equatable, Sendable {
    public var id: String
    public var type: String
    public var label: String
    public var baseURL: String
    public var keyEnv: String
    public var keychainService: String
    public var defaultModel: String
    public var inputNanoUSD: Int64
    public var outputNanoUSD: Int64
    /// An edit: every field the form holds is sent, so one the person emptied is cleared. The
    /// default model and the saved models, which the form does not hold, are left alone.
    public var replacesFields: Bool

    public init(
        id: String,
        type: String = "openai_compat",
        label: String = "",
        baseURL: String,
        keyEnv: String = "",
        keychainService: String = "",
        defaultModel: String = "",
        inputNanoUSD: Int64 = 0,
        outputNanoUSD: Int64 = 0,
        replacesFields: Bool = false
    ) {
        self.replacesFields = replacesFields
        self.id = id
        self.type = type
        self.label = label
        self.baseURL = baseURL
        self.keyEnv = keyEnv
        self.keychainService = keychainService
        self.defaultModel = defaultModel
        self.inputNanoUSD = inputNanoUSD
        self.outputNanoUSD = outputNanoUSD
    }

    /// `vani config models --add-provider` arguments for this provider entry.
    public var arguments: [String] {
        var args = ["config", "models", "--add-provider", id]
        func add(_ flag: String, _ value: String, when present: Bool) {
            if present || replacesFields { args += [flag, value] }
        }
        add("--provider-type", type, when: !type.isEmpty)
        add("--provider-label", label, when: !label.isEmpty)
        add("--base-url", baseURL, when: !baseURL.isEmpty)
        add("--key-env", keyEnv, when: !keyEnv.isEmpty)
        add("--keychain-service", keychainService, when: !keychainService.isEmpty)
        if !defaultModel.isEmpty { args += ["--default-model", defaultModel] }
        add("--input-price", String(inputNanoUSD), when: inputNanoUSD > 0)
        add("--output-price", String(outputNanoUSD), when: outputNanoUSD > 0)
        return args
    }
}

public struct ModelSwitchClient: Sendable {
    public static let timeout: TimeInterval = 15
    /// Every provider with its presets and saved models (at most 200 each), for every workflow.
    static let maxOutputBytes = 1 << 20
    /// Fallback decision key route used when `vani config models` is unavailable or times out.
    public static let fallbackDecisionKeyRoute = ModelKeyRoute(service: Keychain.openRouterService, envVar: "OPENROUTER_API_KEY")

    public let vaniBinary: URL
    public let configPath: String?
    public let stateDir: String?
    let timeout: TimeInterval

    public init(vaniBinary: URL, configPath: String? = nil, stateDir: String? = nil, timeout: TimeInterval = ModelSwitchClient.timeout) {
        self.vaniBinary = vaniBinary
        self.configPath = configPath
        self.stateDir = stateDir
        self.timeout = timeout
    }

    public func load() throws -> ModelChoices {
        try call(["config", "models"])
    }

    /// Saves the selection. Vani validates the whole config before it writes, so a refused
    /// selection leaves the file as it was.
    public func save(_ selection: ModelSelection) throws -> ModelChoices {
        guard !selection.isEmpty else {
            throw BankError("Choose a decision model, a language model, or a workflow override to save")
        }
        return try call(selection.arguments)
    }

    /// Adds or updates a provider entry in `providers.<id>`. Vani validates the config atomically.
    public func saveProvider(_ provider: CustomProviderSpec) throws -> ModelChoices {
        let trimmed = provider.id.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw BankError("Provider ID is required")
        }
        return try call(provider.arguments)
    }

    /// Removes a provider entry from `providers.<id>`.
    public func removeProvider(id: String) throws -> ModelChoices {
        let trimmed = id.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw BankError("Provider ID is required")
        }
        return try call(["config", "models", "--remove-provider", trimmed])
    }

    private func call(_ args: [String]) throws -> ModelChoices {
        try VaniProcess.call(vaniBinary, args, configPath: configPath, stateDir: stateDir, input: nil,
                             timeout: timeout, maxOutputBytes: Self.maxOutputBytes,
                             tooOld: "this vani is too old for the model switch; rebuild the app")
    }
}

extension DraftSettings {
    /// The model switch for the same config drafting uses.
    public func modelSwitchClient(vaniBinary: URL) -> ModelSwitchClient {
        ModelSwitchClient(vaniBinary: vaniBinary,
                          configPath: vaniConfig.isEmpty ? nil : vaniConfig,
                          stateDir: vaniStateDir.isEmpty ? nil : vaniStateDir)
    }
}

/// Reads, saves and removes model keys. The live store is the login Keychain; tests use a fake.
public protocol ModelKeyStore: Sendable {
    func exists(service: String) -> Bool?
    func save(_ key: String, service: String) throws
    func remove(service: String) throws
}

public struct KeychainModelKeyStore: ModelKeyStore {
    public init() {}
    public func exists(service: String) -> Bool? { Keychain.itemExists(service: service) }
    public func save(_ key: String, service: String) throws { try Keychain.setModelKey(key, service: service) }
    public func remove(service: String) throws { try Keychain.removeModelKey(service: service) }
}
