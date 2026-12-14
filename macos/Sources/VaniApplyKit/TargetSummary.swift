import Foundation

/// The owner's target summary (`target_summary` in Vani's config) and the status
/// of its `identifying-words.txt` guard, read and saved through
/// `vani config target-summary`. Vani owns validation and writes the files;
/// identifying terms are never echoed back.
public struct TargetSummary: Decodable, Equatable, Sendable {
    public var text: String
    public var maxBytes: Int
    public var identifyingWordsPath: String
    public var identifyingWordsOK: Bool
    public var identifyingWordsMissing: Bool
    public var identifyingWordsReason: String?

    enum CodingKeys: String, CodingKey {
        case text = "target_summary"
        case maxBytes = "max_bytes"
        case identifyingWordsPath = "identifying_words_path"
        case identifyingWordsOK = "identifying_words_ok"
        case identifyingWordsMissing = "identifying_words_missing"
        case identifyingWordsReason = "identifying_words_reason"
    }

    public init(text: String, maxBytes: Int = 4096, identifyingWordsPath: String = "",
                identifyingWordsOK: Bool = false, identifyingWordsMissing: Bool = false,
                identifyingWordsReason: String? = nil) {
        self.text = text
        self.maxBytes = maxBytes
        self.identifyingWordsPath = identifyingWordsPath
        self.identifyingWordsOK = identifyingWordsOK
        self.identifyingWordsMissing = identifyingWordsMissing
        self.identifyingWordsReason = identifyingWordsReason
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        text = try c.decodeIfPresent(String.self, forKey: .text) ?? ""
        maxBytes = try c.decodeIfPresent(Int.self, forKey: .maxBytes) ?? 4096
        identifyingWordsPath = try c.decodeIfPresent(String.self, forKey: .identifyingWordsPath) ?? ""
        identifyingWordsOK = try c.decodeIfPresent(Bool.self, forKey: .identifyingWordsOK) ?? false
        identifyingWordsMissing = try c.decodeIfPresent(Bool.self, forKey: .identifyingWordsMissing) ?? false
        identifyingWordsReason = try c.decodeIfPresent(String.self, forKey: .identifyingWordsReason)
    }
}

public struct TargetSummaryClient: Sendable {
    public static let timeout: TimeInterval = 15
    static let maxOutputBytes = 64 << 10

    public let vaniBinary: URL
    public let configPath: String?
    public let stateDir: String?
    /// Why every call refuses (the saved settings could not be read), or nil: a write never falls back to the
    /// default config and state.
    public let refusal: String?
    let timeout: TimeInterval

    public init(vaniBinary: URL, configPath: String? = nil, stateDir: String? = nil,
                timeout: TimeInterval = TargetSummaryClient.timeout, refusal: String? = nil) {
        self.vaniBinary = vaniBinary
        self.configPath = configPath
        self.stateDir = stateDir
        self.timeout = timeout
        self.refusal = refusal
    }

    public func load() throws -> TargetSummary {
        try call(["config", "target-summary"], input: nil)
    }

    /// Replace `target_summary`; empty clears it. Vani validates against
    /// `identifying-words.txt` before saving.
    public func save(_ text: String) throws -> TargetSummary {
        try call(["config", "target-summary", "--set"], input: Data(text.utf8))
    }

    /// Merge one-term-per-line entries into `identifying-words.txt` (mode 0600): terms already
    /// listed are kept and not repeated. Vani never echoes the terms back in its reply.
    public func saveIdentifyingWords(_ lines: String) throws -> TargetSummary {
        try call(["config", "target-summary", "--set-words"], input: Data(lines.utf8))
    }

    private func call(_ args: [String], input: Data?) throws -> TargetSummary {
        if let refusal { throw BankError(refusal, code: DraftSettings.LoadError.code) }
        return try VaniProcess.call(vaniBinary, args, configPath: configPath, stateDir: stateDir, input: input,
                             timeout: timeout, maxOutputBytes: Self.maxOutputBytes,
                             tooOld: "this vani is too old for target summary editing; rebuild the app")
    }
}

extension DraftSettings {
    /// Target summary and identifying-words client for the configured Vani config/state.
    public func targetSummaryClient(vaniBinary: URL) -> TargetSummaryClient {
        TargetSummaryClient(vaniBinary: vaniBinary,
                            configPath: vaniConfig.isEmpty ? nil : vaniConfig,
                            stateDir: vaniStateDir.isEmpty ? nil : vaniStateDir)
    }
}
