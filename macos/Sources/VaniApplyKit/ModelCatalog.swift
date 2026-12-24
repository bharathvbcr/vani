import Foundation

/// What a provider says it serves now, as `vani config models --catalog` replies.
public struct ModelCatalog: Decodable, Equatable, Sendable {
    public var provider: String
    public var models: [ModelChoices.LLMModel]
    /// The list is only part of what the provider serves.
    public var truncated: Bool

    enum CodingKeys: String, CodingKey { case provider, models, truncated }

    public init(provider: String, models: [ModelChoices.LLMModel], truncated: Bool = false) {
        self.provider = provider
        self.models = models
        self.truncated = truncated
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        provider = try c.decode(String.self, forKey: .provider)
        models = try c.decode([ModelChoices.LLMModel].self, forKey: .models)
        truncated = try c.decodeIfPresent(Bool.self, forKey: .truncated) ?? false
    }

    /// The models whose id or label holds every word of `query`, in the provider's order.
    public func matching(_ query: String) -> [ModelChoices.LLMModel] {
        let words = query.split(whereSeparator: \.isWhitespace).map(String.init)
        guard !words.isEmpty else { return models }
        return models.filter { m in
            words.allSatisfy { m.id.localizedStandardContains($0) || m.label.localizedStandardContains($0) }
        }
    }
}

/// Reads a provider's live model list through vani. It calls no model and saves nothing. The
/// provider's key goes from the login Keychain into that one child's environment; Claude's
/// comes from anthropic-account, as it does for every other launch.
public struct ModelCatalogClient: Sendable {
    public static let timeout: TimeInterval = 30
    static let maxOutputBytes = 2 << 20

    let vaniBinary: URL
    let configPath: String?
    let stateDir: String?
    let account: String?
    let launcher: URL?
    let timeout: TimeInterval
    let key: @Sendable (String) throws -> String?

    public init(vaniBinary: URL, configPath: String? = nil, stateDir: String? = nil, account: String? = nil,
                launcher: URL? = AnthropicAccount.locate(), timeout: TimeInterval = ModelCatalogClient.timeout,
                key: @escaping @Sendable (String) throws -> String? = { try Keychain.genericPassword(service: $0) }) {
        self.vaniBinary = vaniBinary
        self.configPath = configPath
        self.stateDir = stateDir
        self.account = account
        self.launcher = launcher
        self.timeout = timeout
        self.key = key
    }

    public func load(_ provider: ModelChoices.LLMProvider) throws -> ModelCatalog {
        let arguments = ["config", "models", "--catalog", provider.id]
        var environment = VaniProcess.environment(configPath: configPath, stateDir: stateDir)
        environment["VANI_NO_KEYCHAIN"] = "1" // this app is the one Keychain reader for a vani it starts
        var program = vaniBinary, argv = arguments
        if DemoMode.root != nil {
            // The shim answers from its own list; no account and no key are looked up.
        } else if provider.usesAnthropicAccount {
            guard let launcher else {
                throw BankError("Listing Claude models needs anthropic-account, which is not installed. You can still type a model ID.")
            }
            if let account, !account.isEmpty, !AnthropicAccount.isValidName(account) {
                throw BankError("The saved Anthropic account name is not valid; choose one in Settings")
            }
            program = launcher
            argv = AnthropicAccount.execArguments(account: account, command: vaniBinary, arguments: arguments)
        } else if provider.listNeedsKey, let variable = provider.keyEnvs.first {
            let service = provider.keychainService, read = key
            guard let value = try DraftRunner.bounded({ try read(service) }, seconds: timeout),
                  !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
                throw BankError("Save an API key for \(provider.label) to list its models. You can still type a model ID.")
            }
            environment[variable] = value
        }
        let out = VaniProcess.run(program, arguments: argv, environment: environment, input: nil,
                                  timeout: timeout, maxOutputBytes: Self.maxOutputBytes)
        if let launchError = out.launchError { throw BankError(launchError) }
        if out.timedOut { throw BankError("\(provider.label) did not send its model list within \(Int(timeout)) s") }
        if out.truncated { throw VaniProcess.tooLarge(Self.maxOutputBytes) }
        struct Failure: Decodable { let error: String }
        if let failure = try? JSONDecoder().decode(Failure.self, from: out.stdout) { throw BankError(failure.error) }
        guard out.status == 0, let catalog = try? JSONDecoder().decode(ModelCatalog.self, from: out.stdout) else {
            throw BankError(AnthropicAccount.refusal(in: out.stderr) ?? "vani could not list \(provider.label)'s models")
        }
        return catalog
    }
}

extension ModelChoices.LLMProvider {
    /// Claude itself: its key is anthropic-account's, never a Keychain item this app edits.
    public var usesAnthropicAccount: Bool { type == "anthropic" && !custom }
    /// OpenRouter publishes its list; every other provider with a key wants it.
    var listNeedsKey: Bool { id != "openrouter" && !keychainService.isEmpty }
}

extension DraftSettings {
    /// The live model lists, for the same config and account drafting uses.
    public func modelCatalogClient(vaniBinary: URL) -> ModelCatalogClient {
        ModelCatalogClient(vaniBinary: vaniBinary,
                           configPath: vaniConfig.isEmpty ? nil : vaniConfig,
                           stateDir: vaniStateDir.isEmpty ? nil : vaniStateDir,
                           account: anthropicAccount.isEmpty ? nil : anthropicAccount)
    }
}
