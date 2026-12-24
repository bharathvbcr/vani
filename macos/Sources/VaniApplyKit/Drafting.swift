import Foundation

// Runs `vani draft` (Vani's Go CLI) for one answer draft. Vani resolves
// provider keys from the environment only (Manvi's credential policy). When
// Vani's config names the anthropic provider, `vani` is started through
// `anthropic-account exec`, the one place on this Mac that picks the Console
// organisation and puts its key (and workspace, if listed) into the child's
// environment. This process never reads, holds or passes an Anthropic key.
// The child gets a minimal environment, not this process's, so nothing else
// inherited leaks into it either.

public struct DraftRequest: Codable, Equatable, Sendable {
    public struct Job: Codable, Equatable, Sendable {
        public var company: String?
        public var title: String?
        public var description: String?
        public init(company: String? = nil, title: String? = nil, description: String? = nil) {
            self.company = company
            self.title = title
            self.description = description
        }
    }
    public var question: String
    public var job: Job
    public var max_words: Int?
    /// A later wording of the same question. Nil and 0 are a first draft and are omitted on the wire.
    /// The extension's counter, never page text. Out of 0...8 is refused.
    public var attempt: Int?

    public init(question: String, job: Job = Job(), maxWords: Int? = nil, attempt: Int? = nil) {
        self.question = question
        self.job = job
        self.max_words = maxWords
        self.attempt = attempt
    }

    // `job` and `max_words` may be absent; vani applies its own defaults.
    // `attempt` is omitted when it is nil or 0, so a first draft stays the old request.
    // Both methods are written out, so the keys are too: a custom encode and
    // decode together are not given a synthesized CodingKeys.
    private enum CodingKeys: String, CodingKey {
        case question, job, max_words, attempt
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        question = try c.decode(String.self, forKey: .question)
        job = try c.decodeIfPresent(Job.self, forKey: .job) ?? Job()
        max_words = try c.decodeIfPresent(Int.self, forKey: .max_words)
        attempt = try c.decodeIfPresent(Int.self, forKey: .attempt)
        if let attempt, attempt < 0 || attempt > 8 {
            throw DecodingError.dataCorruptedError(forKey: .attempt, in: c, debugDescription: "attempt is out of range")
        }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(question, forKey: .question)
        try c.encode(job, forKey: .job)
        try c.encodeIfPresent(max_words, forKey: .max_words)
        if let attempt, attempt > 0 {
            try c.encode(attempt, forKey: .attempt)
        }
    }
}

public struct DraftReply: Codable, Equatable, Sendable {
    public var draft: String?
    public var model: String?
    public var evidence_items: Int?
    public var error: String?
    public var code: String?
    /// What an `ungrounded` refusal found unbacked: figure, years, credential or acronym (vani's draft.Kind*).
    /// Nil from a vani that does not say.
    public var kind: String?

    public init(draft: String? = nil, model: String? = nil, evidence_items: Int? = nil, error: String? = nil, code: String? = nil, kind: String? = nil) {
        self.draft = draft
        self.model = model
        self.evidence_items = evidence_items
        self.error = error
        self.code = code
        self.kind = kind
    }

    /// What to tell the person about a draft vani refused for something its records do not back, naming
    /// what that was; the general wording when `kind` is missing or one this app does not know. Nil for any
    /// other reply.
    public var ungroundedText: String? {
        guard code == "ungrounded" else { return nil }
        let tail = "so Vani threw it away. Try again, or write this answer yourself."
        let own = "your own records (knowledge base, target summary or notes)"
        switch kind {
        case "figure": return "The draft named a figure (a number or a count) that isn't in your knowledge base or the posting, \(tail)"
        case "years": return "The draft named a number of years of experience that isn't in \(own), \(tail)"
        case "credential": return "The draft named a credential (a degree, a certification or a licence) that isn't in \(own), \(tail)"
        case "acronym": return "The draft named an acronym that isn't in your knowledge base or the posting, \(tail)"
        default: return "The draft said something your records don't back (a figure, years of experience, a credential or an acronym), \(tail)"
        }
    }

    static func failure(_ code: String, _ message: String) -> DraftReply { DraftReply(error: message, code: code) }

    public var asJSONObject: [String: Any] {
        var out: [String: Any] = [:]
        if let draft { out["draft"] = draft }
        if let model { out["model"] = model }
        if let evidence_items { out["evidence_items"] = evidence_items }
        if let error { out["error"] = error }
        if let code { out["code"] = code }
        if let kind { out["kind"] = kind }
        return out
    }
}

/// Manvi's `anthropic-account` launcher: where it is installed, which accounts
/// it lists, and the argv that starts a command through it. It reads no secret
/// here; only its `exec` does, inside the child it becomes.
public enum AnthropicAccount {
    /// Where the launcher is installed (`go install` / Homebrew), checked in order.
    public static var candidates: [URL] {
        guard DemoMode.root == nil else { return [] }
        return [URL(fileURLWithPath: NSHomeDirectory() + "/.local/bin/anthropic-account"),
                URL(fileURLWithPath: "/opt/homebrew/bin/anthropic-account")]
    }

    /// The first executable candidate, or nil when the launcher is not installed.
    public static func locate(candidates: [URL] = AnthropicAccount.candidates) -> URL? {
        candidates.first { FileManager.default.isExecutableFile(atPath: $0.path) }
    }

    /// The launcher's own account-name rule (anthropic-account's accountName),
    /// plus no leading "-" so a saved name never reads as a flag, checked here
    /// so a bad saved name never reaches its argv.
    public static func isValidName(_ name: String) -> Bool {
        !name.isEmpty && name.utf8.count <= 64 && !name.hasPrefix("-")
            && name.unicodeScalars.allSatisfy { CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-").contains($0) }
    }

    /// `anthropic-account exec [--account NAME] -- CMD ARGS…`. An empty account
    /// leaves the pick to the launcher (its registry's first line by default).
    public static func execArguments(account: String?, command: URL, arguments: [String]) -> [String] {
        var argv = ["exec"]
        if let account, !account.isEmpty { argv += ["--account", account] }
        return argv + ["--", command.path] + arguments
    }

    /// The launcher's refusal, from its stderr: only lines it wrote itself
    /// ("anthropic-account: …"), which name accounts and files but never a key.
    /// Nil when it wrote none, so the failure is the child's.
    static func refusal(in stderr: Data) -> String? {
        let text = String(decoding: stderr.prefix(16 * 1024), as: UTF8.self)
        guard let first = text.split(separator: "\n").first,
              first.hasPrefix("anthropic-account: "), !first.hasPrefix("anthropic-account: warning:") else { return nil }
        return String(text.prefix(1500)).trimmingCharacters(in: .whitespacesAndNewlines)
    }

    /// The account names `anthropic-account list --json` reports, in registry
    /// order (the first is the default). Throws the launcher's own refusal, such
    /// as no ~/.anthropic-accounts yet.
    public static func list(launcher: URL, timeout: TimeInterval = 10) throws -> [String] {
        let out = VaniProcess.run(launcher, arguments: ["list", "--json"],
                                  environment: VaniProcess.environment(configPath: nil, stateDir: nil),
                                  timeout: timeout, maxOutputBytes: 64 * 1024)
        if let launchError = out.launchError { throw BankError(launchError) }
        if out.timedOut { throw BankError("anthropic-account list did not finish within \(Int(timeout)) s") }
        guard out.status == 0 else {
            throw BankError(refusal(in: out.stderr) ?? "anthropic-account list exited \(out.status ?? -1)")
        }
        struct Row: Decodable { let name: String }
        guard let rows = try? JSONDecoder().decode([Row].self, from: out.stdout) else {
            throw BankError("anthropic-account list --json printed something that is not an account list")
        }
        return rows.map(\.name).filter(isValidName)
    }
}

/// Minimal watchlist inspection for Adzuna board detection. Provider and key routing
/// come from `vani config models` (`ModelSwitchClient.load()`), never duplicated here.
public enum VaniConfig {
    static let maxBytes = 1 << 20

    /// `autofill.provider`: "claude-code" (also for an absent or empty key or an unreadable
    /// config, as vani reads it), "antigravity" or "manvi". Read here, not from
    /// `vani config models`, because it decides whether a form review needs model keys at all.
    public static func autofillProvider(configPath: String?) -> String {
        guard let data = configData(configPath: configPath),
              let p = (try? JSONDecoder().decode(AutofillFile.self, from: data))?.autofill?.provider,
              !p.isEmpty else { return "claude-code" }
        return p
    }

    private struct AutofillFile: Decodable {
        struct Named: Decodable { let provider: String? }
        let autofill: Named?
    }

    /// The watchlist's board kinds, decoded on their own so an unrelated field never breaks it.
    private struct WatchlistFile: Decodable {
        struct Board: Decodable { let ats: String? }
        let watchlist: [Board]?
    }

    /// Whether the config's watchlist has an Adzuna board (`ats` "ad"), whose adapter needs the
    /// owner's Adzuna app id and key (cmd/vani adzunaCredentials reads the same variables).
    /// False when the file is missing, unreadable, oversized or not the shape vani writes.
    public static func hasAdzunaBoard(configPath: String?) -> Bool {
        guard let data = configData(configPath: configPath),
              let file = try? JSONDecoder().decode(WatchlistFile.self, from: data) else { return false }
        return file.watchlist?.contains { $0.ats == "ad" } ?? false
    }

    /// The config file's bytes, at most `maxBytes`; nil when missing, unreadable or larger.
    private static func configData(configPath: String?) -> Data? {
        let path = DemoMode.root?.config.path ?? configPath.flatMap { $0.isEmpty ? nil : $0 } ?? VaniProcess.defaultConfigPath
        guard let h = FileHandle(forReadingAtPath: path) else { return nil }
        defer { try? h.close() }
        guard let data = try? h.read(upToCount: maxBytes + 1), data.count <= maxBytes else { return nil }
        return data
    }
}

/// Where a model key lives in the login Keychain and the variable a vani the app starts
/// receives it in. Never the key.
public struct ModelKeyRoute: Equatable, Sendable {
    public let service: String
    public let envVar: String

    /// The Google AI Studio key: the gemini llm provider and the Gemini decision model.
    public static let aiStudio = ModelKeyRoute(service: Keychain.geminiService, envVar: "GEMINI_API_KEY")
}

/// Where an injected key lookup comes from.
public typealias KeyLookup = @Sendable () throws -> String?

public enum Keychain {
    public static let anthropicService = "anthropic-api-key"
    /// The decision model's key (OpenRouter), passed to `vani suggest` as OPENROUTER_API_KEY.
    public static let openRouterService = "openrouter-api-key"
    /// SubQ's key (subq-snap), passed as SUBQ_API_KEY when decide.provider is subq.
    public static let subqService = "subq-api-key"
    /// The Google AI Studio key, passed as GEMINI_API_KEY to the gemini llm provider and the
    /// Gemini decision model.
    public static let geminiService = "gemini-api-key"
    /// The owner's Adzuna app id and key as one item, "APP_ID:APP_KEY", passed to a run as
    /// VANI_ADZUNA_APP_ID and VANI_ADZUNA_APP_KEY when the watchlist has an Adzuna board
    /// (docs/SETUP.md). Not a model key, so not in `modelKeyServices`: Settings does not edit it.
    public static let adzunaService = "adzuna-api-key"
    /// Known built-in default model-key items shown by Settings.
    public static let modelKeyServices = [openRouterService, subqService, geminiService]
    /// Maximum byte length of a validated `{provider}-api-key` Keychain service name.
    public static let maxModelServiceBytes = 64
    private static let modelServiceSuffix = "-api-key"
    /// A pasted key longer than this is not a key.
    public static let maxModelKeyBytes = 4096

    /// Whether `service` is a valid provider-keyed Keychain service name matching
    /// `^[a-z0-9-]+-api-key$` up to 64 bytes, rejecting empty segments, leading or
    /// trailing hyphens in the provider slug, uppercase letters, whitespace, non-ASCII,
    /// and path separators.
    public static func isValidModelService(_ service: String) -> Bool {
        guard !service.isEmpty, service.utf8.count <= maxModelServiceBytes,
              service.hasSuffix(modelServiceSuffix) else { return false }
        let slug = service.dropLast(modelServiceSuffix.count)
        guard !slug.isEmpty, slug.first != "-", slug.last != "-" else { return false }
        var prevHyphen = false
        for b in slug.utf8 {
            if (b >= 0x61 && b <= 0x7A) || (b >= 0x30 && b <= 0x39) {
                prevHyphen = false
            } else if b == 0x2D {
                if prevHyphen { return false }
                prevHyphen = true
            } else {
                return false
            }
        }
        return true
    }

    /// A pasted key as it will be stored: trimmed, one line, printable ASCII, bounded. The
    /// error never repeats the value.
    public static func validatedModelKey(_ raw: String) throws -> String {
        let key = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !key.isEmpty else { throw BankError("The key is empty") }
        guard key.utf8.count <= maxModelKeyBytes else { throw BankError("The key is longer than \(maxModelKeyBytes) bytes") }
        guard key.unicodeScalars.allSatisfy({ $0.value > 0x20 && $0.value < 0x7F }) else {
            throw BankError("The key holds a space, line break or character a key does not have; paste only the key")
        }
        return key
    }

    /// Reports whether `service` is a built-in model-key service or a valid custom provider
    /// Keychain service name (`<lowercase-slug>-api-key`, never `anthropic-api-key`).
    public static func isAllowedModelKeyService(_ service: String) -> Bool {
        if modelKeyServices.contains(service) { return true }
        guard service != anthropicService, service.utf8.count <= 128, service.hasSuffix("-api-key") else {
            return false
        }
        let prefix = service.dropLast("-api-key".count)
        guard let first = prefix.unicodeScalars.first,
              (first.value >= 0x61 && first.value <= 0x7A) || (first.value >= 0x30 && first.value <= 0x39) else {
            return false
        }
        return prefix.unicodeScalars.allSatisfy { s in
            (s.value >= 0x61 && s.value <= 0x7A) || (s.value >= 0x30 && s.value <= 0x39) || s.value == 0x2D
        }
    }

    /// Saves a model key for (service, current user), replacing any earlier one. Only valid
    /// `{provider}-api-key` services may be written. The value goes to the Keychain only: never
    /// to a file, an argument or a log.
    public static func setModelKey(_ raw: String, service: String, account: String = NSUserName()) throws {
        if DemoMode.root != nil {
            // The same checks, and nothing kept.
            return try setModelKey(raw, service: service, account: account, update: { _, _ in errSecSuccess }, add: { _ in errSecSuccess })
        }
        try setModelKey(raw, service: service, account: account,
                        update: { SecItemUpdate($0 as CFDictionary, $1 as CFDictionary) },
                        add: { SecItemAdd($0 as CFDictionary, nil) })
    }

    static func setModelKey(_ raw: String, service: String, account: String = NSUserName(),
                            update: ([String: Any], [String: Any]) -> OSStatus,
                            add: ([String: Any]) -> OSStatus) throws {
        guard isValidModelService(service) else { throw BankError("\(service) is not a model-key item") }
        let key = try validatedModelKey(raw)
        let match: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let data = Data(key.utf8)
        var status = update(match, [kSecValueData as String: data])
        if status == errSecItemNotFound {
            var addItem = match
            addItem[kSecValueData as String] = data
            addItem[kSecAttrLabel as String] = service
            status = add(addItem)
        }
        guard status == errSecSuccess else { throw BankError("The Keychain refused to save \(service) (status \(status))") }
    }

    /// Removes the model key for (service, current user); removing an absent one is not an error.
    public static func removeModelKey(service: String, account: String = NSUserName()) throws {
        if DemoMode.root != nil { return try removeModelKey(service: service, account: account, delete: { _ in errSecSuccess }) }
        try removeModelKey(service: service, account: account,
                           delete: { SecItemDelete($0 as CFDictionary) })
    }

    static func removeModelKey(service: String, account: String = NSUserName(),
                               delete: ([String: Any]) -> OSStatus) throws {
        guard isValidModelService(service) else { throw BankError("\(service) is not a model-key item") }
        let match: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        let status = delete(match)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw BankError("The Keychain refused to remove \(service) (status \(status))")
        }
    }

    /// Attributes-only metadata for a Keychain item, read without `kSecReturnData` so polling
    /// never triggers a macOS Keychain access prompt.
    public enum ItemMetadata: Equatable, Sendable {
        case missing
        case present(modificationDate: Date?)
    }

    /// Attributes-only metadata for (service, current user), without reading its secret value.
    /// Returns nil when the Keychain cannot answer.
    public static func itemMetadata(service: String, account: String = NSUserName()) -> ItemMetadata? {
        if DemoMode.root != nil { return modelKeyServices.contains(service) ? .present(modificationDate: nil) : .missing }
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnAttributes as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var out: CFTypeRef?
        switch SecItemCopyMatching(query as CFDictionary, &out) {
        case errSecSuccess:
            let attrs = out as? [String: Any]
            let modified = attrs?[kSecAttrModificationDate as String] as? Date
            return .present(modificationDate: modified)
        case errSecItemNotFound:
            return .missing
        default:
            return nil
        }
    }

    /// Whether an item for (service, current user) exists, without reading its value: an
    /// attributes-only query is never an access prompt. Nil when the Keychain cannot say.
    public static func itemExists(service: String, account: String = NSUserName()) -> Bool? {
        switch itemMetadata(service: service, account: account) {
        case .present: return true
        case .missing: return false
        case nil: return nil
        }
    }

    /// The generic password for (service, current user), or nil when there is none.
    public static func genericPassword(service: String, account: String = NSUserName()) throws -> String? {
        if DemoMode.root != nil { return service == adzunaService ? nil : DemoMode.placeholderKey }
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var out: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &out)
        switch status {
        case errSecSuccess:
            guard let data = out as? Data, let s = String(data: data, encoding: .utf8) else { return nil }
            return s.trimmingCharacters(in: .whitespacesAndNewlines)
        case errSecItemNotFound:
            return nil
        default:
            throw BankError("Keychain refused access to \(service) (status \(status))")
        }
    }
}

public struct DraftRunner: Sendable {
    /// Ceiling on one draft, including loading the knowledge base.
    public static let timeout: TimeInterval = 150
    static let maxOutputBytes = 256 * 1024

    public let vaniBinary: URL
    public let configPath: String?
    public let stateDir: String?
    public let keys: KeySource
    /// The account to pass as --account; nil or empty lets the launcher pick.
    public let account: String?
    public let workspace: String?
    /// Jarvis contact store state, enforced and forwarded to model-backed invocations in `prepare`.
    public let jarvis: JarvisLocation.State
    let key: KeyLookup
    let decisionKey: KeyLookup?
    /// The Google AI Studio key, read when the config's llm.provider is gemini.
    let aiStudioKey: KeyLookup
    /// The Adzuna item ("APP_ID:APP_KEY"), read for a run when the watchlist has an Adzuna board.
    let adzunaKey: KeyLookup
    /// The key of a provider only a workflow uses, by its Keychain service.
    let workflowKey: @Sendable (String) throws -> String?
    let timeout: TimeInterval
    public static let keychainTimeout: TimeInterval = 60
    let keychainTimeout: TimeInterval
    /// When set, every launch (`prepare`, so draft, suggest, resume and run-once) is refused with
    /// this reply instead of starting vani: the settings that say which config and account to
    /// use could not be read, and defaults would run against the wrong ones.
    public let refusal: DraftReply?

    /// How vani gets an Anthropic key.
    public enum KeySource: Sendable, Equatable {
        /// No key at all: vani starts directly (the host's --no-keychain).
        case noKey
        /// Through this `anthropic-account` when the config names the anthropic
        /// provider; nil when it is not installed, which fails such a run with
        /// code "account" instead of starting vani keyless.
        case anthropicAccount(URL?)
    }

    public init(vaniBinary: URL, configPath: String? = nil, stateDir: String? = nil,
                keys: KeySource = .noKey, account: String? = nil,
                workspace: String? = nil,
                timeout: TimeInterval = DraftRunner.timeout,
                keychainTimeout: TimeInterval = DraftRunner.keychainTimeout,
                key: @escaping KeyLookup = { nil },
                decisionKey: KeyLookup? = nil,
                aiStudioKey: @escaping KeyLookup = { try Keychain.genericPassword(service: Keychain.geminiService) },
                adzunaKey: @escaping KeyLookup = { try Keychain.genericPassword(service: Keychain.adzunaService) },
                workflowKey: @escaping @Sendable (String) throws -> String? = { try Keychain.genericPassword(service: $0) },
                jarvis: JarvisLocation.State = .absent,
                refusal: DraftReply? = nil) {
        self.workflowKey = workflowKey
        self.refusal = refusal
        self.vaniBinary = vaniBinary
        self.configPath = configPath
        self.stateDir = stateDir
        // A demo's vani is the shim, which spends no key, so it starts directly whatever provider the config names.
        self.keys = DemoMode.root == nil ? keys : .noKey
        self.account = account
        self.workspace = workspace
        self.jarvis = jarvis
        self.timeout = timeout
        self.keychainTimeout = keychainTimeout
        self.key = key
        // nil reads the configured provider's item from `vani config models`, so switching
        // decide.provider in Settings switches the key every launch carries.
        self.decisionKey = decisionKey
        self.aiStudioKey = aiStudioKey
        self.adzunaKey = adzunaKey
    }

    /// Validate a request given as Foundation JSON objects (from a browser) into a DraftRequest.
    public static func request(from raw: Any?) throws -> DraftRequest {
        guard let dict = raw as? [String: Any] else { throw BankError("draft needs a request object") }
        let allowed: Set<String> = ["question", "job", "max_words", "attempt"]
        if let extra = dict.keys.first(where: { !allowed.contains($0) }) {
            throw BankError("draft request has an unknown field \(String(extra.prefix(40)))")
        }
        let data = try JSONSerialization.data(withJSONObject: dict)
        do { return try JSONDecoder().decode(DraftRequest.self, from: data) } catch {
            throw BankError("draft request is malformed")
        }
    }

    private var brokenJarvisRefusal: DraftReply? {
        guard case let .broken(reason) = jarvis else { return nil }
        return .failure("unavailable", "Jarvis is configured but unusable (\(reason)); refusing to run a model call without PII protection")
    }

    /// Run one draft. Never throws: every failure is a reply with a code.
    public func run(_ request: DraftRequest) -> DraftReply {
        if let refusal { return refusal }
        if let broken = brokenJarvisRefusal { return broken }
        guard FileManager.default.isExecutableFile(atPath: vaniBinary.path) else {
            return .failure("config", "the vani binary is missing at \(vaniBinary.path)")
        }
        let input: Data
        do { input = try JSONEncoder().encode(request) } catch {
            return .failure("bad_request", "could not encode the request")
        }
        switch invoke(arguments: ["draft"], input: input) {
        case let .failure(f):
            return f
        case let .output(out):
            guard let reply = try? JSONDecoder().decode(DraftReply.self, from: out.stdout),
                  reply.draft != nil || reply.error != nil else {
                if keys != .noKey, let refusal = AnthropicAccount.refusal(in: out.stderr) {
                    return .failure("account", refusal)
                }
                return .failure("provider", VaniExit.noReply(command: "vani draft", out: out, what: "without a reply"))
            }
            return reply
        }
    }

    /// Run `vani <kind>` on a JSON request for the agent and return the reply
    /// as JSON bytes: vani's own object when it wrote one (it always has
    /// "error" on failure), else a {"error","code"} object. Never throws.
    /// Run `vani <kind>` on a JSON request for the agent and return the reply
    /// as JSON bytes: vani's own object when it wrote one (it always has
    /// "error" on failure), else a {"error","code"} object. Never throws.
    public func runJob(_ kind: JobKind, input: Data) -> Data {
        // The keyed resume is not one `vani <kind>`: it is a build and a use (ResumeJob.swift).
        if kind == .resumeJob { return runResumeJob(input: input) }
        let usesModel = kind == .autofill
            ? kind.usesModel(input: input, defaultAutofillProvider: VaniConfig.autofillProvider(configPath: configPath))
            : kind.usesModel(input: input)
        let failure: DraftReply
        switch invoke(arguments: [kind.rawValue], input: input, timeout: kind == .draft ? timeout : kind.timeout, withDecisionKey: kind == .suggest,
                      usesModel: usesModel, maxOutputBytes: kind.maxReplyBytes) {
        case let .failure(f):
            failure = f
        case let .output(out):
            if (try? JSONSerialization.jsonObject(with: out.stdout)) is [String: Any] { return out.stdout }
            if keys != .noKey, let refusal = AnthropicAccount.refusal(in: out.stderr) {
                failure = .failure("account", refusal)
            } else {
                failure = .failure("provider", VaniExit.noReply(command: "vani \(kind.rawValue)", out: out, what: "without a reply"))
            }
        }
        return (try? JSONSerialization.data(withJSONObject: failure.asJSONObject)) ?? Data(#"{"error":"encoding failed","code":"provider"}"#.utf8)
    }

    enum Invocation {
        case output(VaniProcess.Outcome)
        case failure(DraftReply)
    }

    enum Command {
        case run(URL, [String])
        case refused(DraftReply)
    }

    /// Queries `vani config models` once to discover active provider and key routing.
    /// Returns nil when `vani` is missing, times out, or returns an unreadable reply so
    /// the subsequent `vani` invocation can still run and surface its own config error.
    private func loadModels() -> ModelChoices? {
        try? ModelSwitchClient(vaniBinary: vaniBinary, configPath: configPath, stateDir: stateDir).load()
    }

    /// The program and argv that start `vani <arguments>`: through
    /// anthropic-account when Vani's config names the anthropic provider, else
    /// vani itself. Both paths are absolute, because the child's PATH is only
    /// the system folders.
    func command(_ arguments: [String], usesModel: Bool = true, models: ModelChoices? = nil) -> Command {
        guard usesModel, case let .anthropicAccount(launcher) = keys, let models else {
            return .run(vaniBinary, arguments)
        }
        if models.llm.provider != "anthropic" {
            // Claude on one workflow only still needs its key. Without the launcher that
            // workflow reports it, and the rest of the run goes ahead.
            guard models.workflows.contains(where: { $0.overridden && $0.provider == "anthropic" }),
                  let launcher, FileManager.default.isExecutableFile(atPath: launcher.path),
                  account.map({ $0.isEmpty || AnthropicAccount.isValidName($0) }) ?? true else {
                return .run(vaniBinary, arguments)
            }
            return .run(launcher, AnthropicAccount.execArguments(account: account, command: vaniBinary, arguments: arguments))
        }
        guard let launcher, FileManager.default.isExecutableFile(atPath: launcher.path) else {
            let looked = launcher.map { [$0] } ?? AnthropicAccount.candidates
            return .refused(.failure("account", "anthropic-account is not installed (looked at \(looked.map(\.path).joined(separator: ", "))); Vani's config names the anthropic provider, which needs it"))
        }
        if let account, !account.isEmpty, !AnthropicAccount.isValidName(account) {
            return .refused(.failure("account", "the saved Anthropic account name is not valid; choose one in Settings"))
        }
        return .run(launcher, AnthropicAccount.execArguments(account: account, command: vaniBinary, arguments: arguments))
    }

    /// How to start one `vani` job: the program, its argv and its environment,
    /// keys included.
    public struct Launch: Sendable {
        public var program: URL
        public var arguments: [String]
        public var environment: [String: String]
        /// What became of the decision model's key, so a launch that goes ahead
        /// without it can say so rather than start a model-less job unannounced.
        public var decisionKey: KeyOutcome = .notRequested
    }

    /// The decision model's key (OPENROUTER_API_KEY) as a launch found it.
    public enum KeyOutcome: Sendable, Equatable {
        /// The job does not take the key (`withDecisionKey` was false).
        case notRequested
        /// The Keychain gave a key, now in the child's environment only.
        case present
        /// The Keychain holds no such item (or an empty one).
        case notFound
        /// The read was refused or outlived its bound; the reason names the
        /// service and status, never a value.
        case failed(String)

        public var isPresent: Bool { self == .present }
    }

    /// The launch for `vani <arguments>` with the minimal environment and, for a
    /// job that calls a model, its keys (`addKeys`), or the reply that refuses
    /// it. It may wait on a Keychain prompt, up to `keychainTimeout`, so call it
    /// off the main thread.
    public func prepare(_ arguments: [String], withDecisionKey: Bool = false, usesModel: Bool = true) -> Prepared {
        if let refusal { return .refused(refusal) }
        // Autofill with external CLI providers (claude-code, antigravity) passes usesModel: false
        // to skip Vani's own API keys, but still sends prompts to an external model and requires
        // Jarvis PII containment.
        let needsJarvisGuard = usesModel || arguments.first == JobKind.autofill.rawValue
        if needsJarvisGuard, let broken = brokenJarvisRefusal { return .refused(broken) }
        let needsModels = usesModel && (keys != .noKey || withDecisionKey)
        let models = needsModels ? loadModels() : nil
        let program: URL, argv: [String]
        switch command(arguments, usesModel: usesModel, models: models) {
        case let .refused(f): return .refused(f)
        case let .run(p, a): (program, argv) = (p, a)
        }
        var env = VaniProcess.environment(configPath: configPath, stateDir: stateDir)
        if needsJarvisGuard, case let .configured(loc) = jarvis {
            env["VANI_JARVIS_BINARY"] = loc.binary
            env["VANI_JARVIS_ROOT"] = loc.root
            if !loc.bank.isEmpty { env["VANI_JARVIS_BANK"] = loc.bank }
        }
        // A job that calls no model gets no model key, workspace or decision key.
        var outcome = KeyOutcome.notRequested
        if usesModel, let failure = addKeys(to: &env, withDecisionKey: withDecisionKey, models: models, outcome: &outcome) { return .refused(failure) }
        addAdzunaKey(to: &env, arguments: arguments)
        return .launch(Launch(program: program, arguments: argv, environment: env, decisionKey: outcome))
    }

    public enum Prepared: Sendable {
        case launch(Launch)
        case refused(DraftReply)
    }

    /// A Keychain read can block on a macOS "allow access" prompt that nobody
    /// answers; the agent has one job slot, so the wait is capped. A read that
    /// outlives the cap is abandoned (its thread ends when the prompt does).
    static func bounded(_ lookup: @escaping KeyLookup, seconds: TimeInterval) throws -> String? {
        let done = DispatchSemaphore(value: 0)
        let box = KeyBox()
        DispatchQueue.global(qos: .userInitiated).async {
            box.set(Result { try lookup() })
            done.signal()
        }
        guard done.wait(timeout: .now() + seconds) == .success, let r = box.get() else {
            throw BankError("the Keychain prompt was not answered within \(Int(seconds)) s; allow Vani Apply to read the key, then try again")
        }
        return try r.get()
    }

    /// Start `vani <subcommand>` with the minimal environment. No key is added
    /// here: on the anthropic path anthropic-account adds it after this
    /// environment, in the process it replaces itself with.
    func invoke(_ subcommand: String, input: Data, timeout: TimeInterval? = nil, withDecisionKey: Bool = false,
                usesModel: Bool = true, maxOutputBytes: Int = DraftRunner.maxOutputBytes) -> Invocation {
        invoke(arguments: [subcommand], input: input, timeout: timeout, withDecisionKey: withDecisionKey,
               usesModel: usesModel, maxOutputBytes: maxOutputBytes)
    }

    /// `vani <arguments>` through `prepare`, so the keys, launcher and refusal are the ones every
    /// other job gets. `extraEnvironment` is added to the launch's, after the keys; `cancellation`
    /// ends the child early (the reply is then the failure code "cancelled"), unless `keepCancelledOutput`
    /// is set and says yes to what the child wrote on its way out: that is handed back as the output, so
    /// a caller that reads the cost of a call the owner stopped after the model was paid sees it.
    /// The predicate decides what a readable stopped reply is for that caller (`singleCancelledObject`
    /// for one JSON object); it must refuse truncated output. A caller that sets it must treat a
    /// stopped reply as a stop. Nothing is read from
    /// the Keychain for a call with `usesModel` false.
    func invoke(arguments: [String], input: Data? = nil, timeout: TimeInterval? = nil, withDecisionKey: Bool = false,
                usesModel: Bool = true, maxOutputBytes: Int = DraftRunner.maxOutputBytes,
                extraEnvironment: [String: String] = [:], cancellation: CancelFlag? = nil, keepCancelledOutput: (@Sendable (VaniProcess.Outcome) -> Bool)? = nil,
                onStdout: (@Sendable (Data) -> Void)? = nil) -> Invocation {
        let launch: Launch
        switch prepare(arguments, withDecisionKey: withDecisionKey, usesModel: usesModel) {
        case let .refused(f): return .failure(f)
        case let .launch(l): launch = l
        }
        let name = arguments.prefix { !$0.hasPrefix("-") }.prefix(2).joined(separator: " ")
        let t = timeout ?? self.timeout
        let out = VaniProcess.run(launch.program, arguments: launch.arguments,
                                  environment: launch.environment.merging(extraEnvironment) { _, extra in extra }, input: input,
                                  timeout: t, maxOutputBytes: maxOutputBytes, cancellation: cancellation, onStdout: onStdout)
        if out.cancelled {
            if let keep = keepCancelledOutput, keep(out) { return .output(out) }
            return .failure(.failure("cancelled", "vani \(name) was cancelled"))
        }
        if let launchError = out.launchError { return .failure(.failure("config", launchError)) }
        if out.timedOut { return .failure(.failure("timeout", "vani \(name) did not finish within \(Int(t)) s")) }
        return .output(out)
    }

    /// Whether a stopped child's stdout is one complete JSON object that says it was cancelled.
    @Sendable static func singleCancelledObject(_ out: VaniProcess.Outcome) -> Bool {
        guard !out.truncated, let object = (try? JSONSerialization.jsonObject(with: out.stdout)) as? [String: Any] else { return false }
        return object["code"] as? String == "cancelled"
    }

    /// The model keys a job that spends budget is given; a reply when the Keychain read failed.
    private func addKeys(to env: inout [String: String], withDecisionKey: Bool, models: ModelChoices?, outcome: inout KeyOutcome) -> DraftReply? {
        if keys == .noKey {
            do {
                if let k = try Self.bounded(key, seconds: keychainTimeout), !k.isEmpty {
                    env["ANTHROPIC_API_KEY"] = k
                }
            } catch {
                return .failure("keychain", String(describing: error))
            }
        }
        if let workspace, !workspace.isEmpty { env["ANTHROPIC_WORKSPACE_ID"] = workspace }
        // An LLM provider backed by a login Keychain item (such as Google AI Studio) needs its
        // key before starting: without it every model call fails, so the launch is refused here
        // with the fix rather than started keyless. `.noKey` (the host's --no-keychain) reads no
        // Keychain item for the llm.
        if keys != .noKey, let llmRoute = models?.llmKeyRoute {
            env["VANI_NO_KEYCHAIN"] = "1"
            let lookup: KeyLookup
            if llmRoute.service == Keychain.geminiService {
                lookup = aiStudioKey
            } else {
                lookup = { try Keychain.genericPassword(service: llmRoute.service) }
            }
            let providerID: String = models?.llm.provider ?? ""
            let providerLabel: String = models?.activeLLMProvider?.label ?? (providerID.isEmpty ? "the configured language model" : providerID)
            do {
                guard let k = try Self.bounded(lookup, seconds: keychainTimeout),
                      !k.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
                    return .failure("keychain", "Vani's config uses \(providerLabel) (llm.provider \(providerID)), and there is no API key in the login Keychain (\(llmRoute.service)). Paste one in Settings.")
                }
                env[llmRoute.envVar] = k
            } catch {
                return .failure("keychain", String(describing: error))
            }
        }
        // The decision key is optional for a launch (the model is just off without it), but
        // never silently so: the outcome says which of absent, refused or unanswered it was.
        if withDecisionKey {
            // The app is the one reader of this key for a vani it starts: whatever it read
            // (or was refused, or was not answered in time) is the outcome, and vani must not
            // ask the Keychain again behind it (a second prompt, from another binary, after a
            // refusal; cmd/vani/keychain.go honours the variable).
            env["VANI_NO_KEYCHAIN"] = "1"
            let route = models?.decisionKeyRoute ?? ModelSwitchClient.fallbackDecisionKeyRoute
            let lookup: KeyLookup = decisionKey ?? { try Keychain.genericPassword(service: route.service) }
            do {
                if let held = env[route.envVar], !held.isEmpty {
                    // A decision provider that shares a key with the llm (e.g. Gemini) reuses it.
                    outcome = .present
                } else if let k = try Self.bounded(lookup, seconds: keychainTimeout),
                   !k.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                    env[route.envVar] = k
                    outcome = .present
                } else {
                    outcome = .notFound
                }
            } catch {
                outcome = .failed(String(describing: error))
            }
        }
        addWorkflowKeys(to: &env, models: models)
        return nil
    }

    /// The keys of providers only a workflow uses (cover letters on a custom gateway, say). An
    /// absent or refused one never refuses the launch: that workflow alone reports it, and every
    /// other runs. The decision model's and the llm's own keys are `addKeys`' to answer for.
    private func addWorkflowKeys(to env: inout [String: String], models: ModelChoices?) {
        guard keys != .noKey, let models else { return }
        let lookup = workflowKey
        for route in models.keyRoutes where env[route.envVar] == nil {
            guard route.envVar != models.decisionKeyRoute.envVar, route.envVar != models.llmKeyRoute?.envVar,
                  Keychain.isAllowedModelKeyService(route.service),
                  let k = try? Self.bounded({ try lookup(route.service) }, seconds: keychainTimeout),
                  !k.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { continue }
            env[route.envVar] = k
        }
    }

    /// The vani commands that read the watchlist's boards: only they are given the Adzuna
    /// credentials (`run-request` asks the daemon, which already holds them).
    static let boardReaders: Set<String> = ["daemon", "run-once"]

    /// A run that reads boards, with an Adzuna board on the watchlist, gets the owner's Adzuna
    /// app id and key: a vani the app starts reads no Keychain (VANI_NO_KEYCHAIN). The item
    /// holds "APP_ID:APP_KEY". Its absence never refuses the launch: the Adzuna board fails that
    /// run with its own message, and every other board is read. `.noKey` reads no item.
    private func addAdzunaKey(to env: inout [String: String], arguments: [String]) {
        guard keys != .noKey, let command = arguments.first, Self.boardReaders.contains(command),
              VaniConfig.hasAdzunaBoard(configPath: configPath) else { return }
        env["VANI_NO_KEYCHAIN"] = "1"
        if let pair = Self.adzunaPair(try? Self.bounded(adzunaKey, seconds: keychainTimeout)) {
            env["VANI_ADZUNA_APP_ID"] = pair.id
            env["VANI_ADZUNA_APP_KEY"] = pair.key
        }
    }

    /// The Adzuna item's "APP_ID:APP_KEY" split at the first colon, both halves trimmed, one
    /// line, printable ASCII and at most 128 bytes; nil for anything else. Never echoes a value.
    static func adzunaPair(_ raw: String?) -> (id: String, key: String)? {
        guard let value = raw else { return nil }
        let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let colon = trimmed.firstIndex(of: ":") else { return nil }
        let id = String(trimmed[..<colon]).trimmingCharacters(in: .whitespaces)
        let key = String(trimmed[trimmed.index(after: colon)...]).trimmingCharacters(in: .whitespaces)
        func ok(_ s: String) -> Bool {
            !s.isEmpty && s.utf8.count <= 128 && s.unicodeScalars.allSatisfy { $0.value > 0x20 && $0.value < 0x7F }
        }
        guard ok(id), ok(key) else { return nil }
        return (id, key)
    }
    /// Runs `vani data <subargs>` with no model keys, returning whether it succeeded and a message.
    public func runDataCommand(_ subargs: [String], timeout: TimeInterval = 60) -> (ok: Bool, message: String) {
        switch invoke(arguments: ["data"] + subargs, input: nil, timeout: timeout, withDecisionKey: false, usesModel: false) {
        case let .failure(f):
            return (false, f.error ?? "vani data failed")
        case let .output(out):
            if let obj = try? JSONSerialization.jsonObject(with: out.stdout) as? [String: Any],
               let err = obj["error"] as? String, !err.isEmpty {
                return (false, err)
            }
            // A non-zero exit is a failure even when stdout carries no error text (a partial wipe or export).
            guard out.status == 0 else {
                return (false, "vani data exited with status \(out.status.map(String.init) ?? "unknown")")
            }
            guard !out.truncated else { return (false, "vani data output was cut short") }
            return (true, "")
        }
    }
}

/// One Keychain result crossing threads.
private final class KeyBox: @unchecked Sendable {
    private let lock = NSLock()
    private var value: Result<String?, Error>?
    func set(_ v: Result<String?, Error>) { lock.lock(); value = v; lock.unlock() }
    func get() -> Result<String?, Error>? { lock.lock(); defer { lock.unlock() }; return value }
}
