import Foundation

/// The "Add provider" form: a name and an address are enough; the id, the key's Keychain item
/// and the variable vani reads it from follow from the name unless the person sets them.
public struct ProviderDraft: Equatable, Sendable {
    /// A provider the form can fill in. The addresses are the ones Manvi's own adapters use.
    public enum Template: String, CaseIterable, Identifiable, Sendable {
        case custom, xai, ollama, lmStudio
        public var id: String { rawValue }
        public var title: String {
            switch self {
            case .custom: "Other"
            case .xai: "xAI"
            case .ollama: "Ollama (this Mac)"
            case .lmStudio: "LM Studio (this Mac)"
            }
        }
        var baseURL: String {
            switch self {
            case .custom: ""
            case .xai: "https://api.x.ai/v1"
            case .ollama: "http://localhost:11434/v1"
            case .lmStudio: "http://localhost:1234/v1"
            }
        }
        var name: String {
            switch self {
            case .custom: ""
            case .xai: "xAI"
            case .ollama: "Ollama"
            case .lmStudio: "LM Studio"
            }
        }
    }

    /// The protocol the provider speaks (vani's providers.<id>.type).
    public enum API: String, CaseIterable, Identifiable, Sendable {
        case openAI = "openai_compat", anthropic, gemini, decisions
        public var id: String { rawValue }
        public var title: String {
            switch self {
            case .openAI: "OpenAI-compatible"
            case .anthropic: "Anthropic-compatible"
            case .gemini: "Gemini-compatible"
            case .decisions: "Decisions API"
            }
        }
    }

    public var name = ""
    public var baseURL = ""
    public var api = API.openAI
    public var needsKey = true
    public var inputPrice = ""
    public var outputPrice = ""
    /// Typed in Advanced; empty derives them from the name.
    public var customID = ""
    public var customKeyEnv = ""
    public var customKeychainService = ""
    /// The provider being edited keeps its id; nil adds a new one.
    public let editing: String?

    public init() { editing = nil }

    public init(_ p: ModelChoices.LLMProvider) {
        editing = p.id
        name = p.label
        baseURL = p.baseURL
        api = API(rawValue: p.type) ?? .openAI
        needsKey = !p.keychainService.isEmpty || !p.keyEnvs.isEmpty
        inputPrice = ModelPrice.dollarsPerMillion(p.inputNanoUSD)
        outputPrice = ModelPrice.dollarsPerMillion(p.outputNanoUSD)
        customID = p.id
        customKeyEnv = p.keyEnvs.joined(separator: ",")
        customKeychainService = p.keychainService
    }

    public mutating func apply(_ t: Template) {
        name = t.name
        baseURL = t.baseURL
        api = .openAI
        needsKey = !t.baseURL.hasPrefix("http://localhost")
    }

    /// Lowercase letters, digits and single hyphens, so the Keychain item built on it is valid.
    public static func slug(_ s: String) -> String {
        let folded = s.folding(options: [.diacriticInsensitive, .caseInsensitive], locale: Locale(identifier: "en_US_POSIX"))
        let parts = folded.lowercased().split { !($0.isASCII && ($0.isLetter || $0.isNumber)) }
        return String(parts.joined(separator: "-").prefix(40)).trimmingCharacters(in: CharacterSet(charactersIn: "-"))
    }

    public var id: String { editing ?? (Self.trim(customID).isEmpty ? Self.slug(name) : Self.trim(customID)) }

    public var keychainService: String {
        guard needsKey else { return "" }
        let typed = Self.trim(customKeychainService)
        return typed.isEmpty ? Self.slug(id) + "-api-key" : typed
    }

    public var keyEnv: String {
        guard needsKey else { return "" }
        let typed = Self.trim(customKeyEnv)
        if !typed.isEmpty { return typed }
        let derived = Self.slug(id).replacingOccurrences(of: "-", with: "_").uppercased() + "_API_KEY"
        return derived.first?.isNumber == true ? "_" + derived : derived
    }

    /// The first thing that stops the form from being saved; vani checks the rest.
    public func problem(existing: [String]) -> String? {
        if Self.trim(name).isEmpty { return "Give the provider a name." }
        if id.isEmpty { return "The name needs a letter or a digit." }
        if editing == nil, existing.contains(id) { return "A provider with the ID \u{201C}\(id)\u{201D} already exists." }
        guard let url = URL(string: Self.trim(baseURL)), let scheme = url.scheme?.lowercased(), url.host()?.isEmpty == false,
              scheme == "https" || scheme == "http" else {
            return "Enter the provider's API address, such as https://api.example.com/v1."
        }
        if needsKey, !Keychain.isValidModelService(keychainService) {
            return "The Keychain item must be lowercase letters, digits and hyphens ending in -api-key."
        }
        for (label, text) in [("input", inputPrice), ("output", outputPrice)] where !Self.trim(text).isEmpty {
            if ModelPrice.nanoUSD(dollarsPerMillion: text) == nil { return "The \(label) price must be US dollars per 1M tokens, such as 4 or 0.25." }
        }
        return nil
    }

    public var spec: CustomProviderSpec {
        CustomProviderSpec(id: id, type: api.rawValue, label: Self.trim(name), baseURL: Self.trim(baseURL),
                           keyEnv: keyEnv, keychainService: keychainService,
                           inputNanoUSD: ModelPrice.nanoUSD(dollarsPerMillion: inputPrice) ?? 0,
                           outputNanoUSD: ModelPrice.nanoUSD(dollarsPerMillion: outputPrice) ?? 0,
                           replacesFields: editing != nil)
    }

    private static func trim(_ s: String) -> String { s.trimmingCharacters(in: .whitespacesAndNewlines) }
}
