import Foundation

// The answer bank, mirroring extension/src/types.ts. The browser extension
// owns capture and matching; this side stores, validates and edits.

public enum FieldKind: String, Codable, CaseIterable, Sendable {
    case text, email, tel, url, number, date, textarea, select, radio, checkbox, file, password, hidden, other

    /// Choice kinds answer with option labels; the rest answer with text.
    public var isChoice: Bool { self == .select || self == .radio || self == .checkbox }
}

public enum Sensitivity: String, Codable, Sendable {
    /// Never stored, never filled.
    case secret
    /// Voluntary self-identification; stored and filled only when opted in.
    case selfID = "self_id"
    case standard
}

public struct Answer: Codable, Equatable, Identifiable, Sendable {
    public var key: String
    public var labels: [String]
    public var kind: FieldKind
    public var value: [String]
    public var sensitivity: Sensitivity
    public var signatures: [String]
    public var uses: Int
    public var fills: Int
    public var updatedAt: String
    public var review: Bool
    /// The posting a review answer was saved for. Absent when the page had no posting key.
    public var postingKey: String?
    /// Unknown JSON fields from newer releases, preserved across load/save cycles.
    public var extra: [String: AnyJSONValue]

    public var id: String { key }

    public init(key: String, labels: [String], kind: FieldKind, value: [String], sensitivity: Sensitivity,
                signatures: [String], uses: Int, fills: Int, updatedAt: String, review: Bool,
                postingKey: String? = nil, extra: [String: AnyJSONValue] = [:]) {
        self.key = key
        self.labels = labels
        self.kind = kind
        self.value = value
        self.sensitivity = sensitivity
        self.signatures = signatures
        self.uses = uses
        self.fills = fills
        self.updatedAt = updatedAt
        self.review = review
        self.postingKey = postingKey
        self.extra = extra
    }

    private enum CodingKeys: String, CodingKey, CaseIterable {
        case key, labels, kind, value, sensitivity, signatures, uses, fills, updatedAt, review, postingKey
    }

    static let knownKeys: Set<String> = Set(CodingKeys.allCases.map(\.rawValue))

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        key = try c.decode(String.self, forKey: .key)
        labels = try c.decode([String].self, forKey: .labels)
        kind = try c.decode(FieldKind.self, forKey: .kind)
        value = try c.decode([String].self, forKey: .value)
        sensitivity = try c.decode(Sensitivity.self, forKey: .sensitivity)
        signatures = try c.decode([String].self, forKey: .signatures)
        uses = try c.decode(Int.self, forKey: .uses)
        fills = try c.decode(Int.self, forKey: .fills)
        updatedAt = try c.decode(String.self, forKey: .updatedAt)
        review = try c.decode(Bool.self, forKey: .review)
        postingKey = try c.decodeIfPresent(String.self, forKey: .postingKey)
        let dyn = try decoder.container(keyedBy: DynamicCodingKey.self)
        var unk: [String: AnyJSONValue] = [:]
        for k in dyn.allKeys where !Self.knownKeys.contains(k.stringValue) {
            if let v = try? dyn.decode(AnyJSONValue.self, forKey: k) { unk[k.stringValue] = v }
        }
        extra = unk
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(key, forKey: .key)
        try c.encode(labels, forKey: .labels)
        try c.encode(kind, forKey: .kind)
        try c.encode(value, forKey: .value)
        try c.encode(sensitivity, forKey: .sensitivity)
        try c.encode(signatures, forKey: .signatures)
        try c.encode(uses, forKey: .uses)
        try c.encode(fills, forKey: .fills)
        try c.encode(updatedAt, forKey: .updatedAt)
        try c.encode(review, forKey: .review)
        try c.encodeIfPresent(postingKey, forKey: .postingKey)
        if !extra.isEmpty {
            var dyn = encoder.container(keyedBy: DynamicCodingKey.self)
            for (k, v) in extra where !Self.knownKeys.contains(k) {
                try dyn.encode(v, forKey: DynamicCodingKey(k))
            }
        }
    }
}

public struct Settings: Codable, Equatable, Sendable {
    public var captureSelfId: Bool
    public var disabledHosts: [String]
    /// Unknown JSON fields from newer releases, preserved across load/save cycles.
    public var extra: [String: AnyJSONValue]

    public init(captureSelfId: Bool = false, disabledHosts: [String] = [], extra: [String: AnyJSONValue] = [:]) {
        self.captureSelfId = captureSelfId
        self.disabledHosts = disabledHosts
        self.extra = extra
    }

    private enum CodingKeys: String, CodingKey, CaseIterable {
        case captureSelfId, disabledHosts
    }

    static let knownKeys: Set<String> = Set(CodingKeys.allCases.map(\.rawValue))

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        captureSelfId = try c.decodeIfPresent(Bool.self, forKey: .captureSelfId) ?? false
        disabledHosts = try c.decodeIfPresent([String].self, forKey: .disabledHosts) ?? []
        let dyn = try decoder.container(keyedBy: DynamicCodingKey.self)
        var unk: [String: AnyJSONValue] = [:]
        for k in dyn.allKeys where !Self.knownKeys.contains(k.stringValue) {
            if let v = try? dyn.decode(AnyJSONValue.self, forKey: k) { unk[k.stringValue] = v }
        }
        extra = unk
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(captureSelfId, forKey: .captureSelfId)
        try c.encode(disabledHosts, forKey: .disabledHosts)
        if !extra.isEmpty {
            var dyn = encoder.container(keyedBy: DynamicCodingKey.self)
            for (k, v) in extra where !Self.knownKeys.contains(k) {
                try dyn.encode(v, forKey: DynamicCodingKey(k))
            }
        }
    }
}

public struct Bank: Codable, Equatable, Sendable {
    public var version: Int
    public var answers: [String: Answer]
    public var settings: Settings
    /// Unknown JSON fields from newer releases, preserved across load/save cycles.
    public var extra: [String: AnyJSONValue]

    public init(version: Int = 1, answers: [String: Answer] = [:], settings: Settings = Settings(), extra: [String: AnyJSONValue] = [:]) {
        self.version = version
        self.answers = answers
        self.settings = settings
        self.extra = extra
    }

    private enum CodingKeys: String, CodingKey, CaseIterable {
        case version, answers, settings
    }

    static let knownKeys: Set<String> = Set(CodingKeys.allCases.map(\.rawValue))

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        version = try c.decode(Int.self, forKey: .version)
        answers = try c.decode([String: Answer].self, forKey: .answers)
        settings = try c.decode(Settings.self, forKey: .settings)
        let dyn = try decoder.container(keyedBy: DynamicCodingKey.self)
        var unk: [String: AnyJSONValue] = [:]
        for k in dyn.allKeys where !Self.knownKeys.contains(k.stringValue) {
            if let v = try? dyn.decode(AnyJSONValue.self, forKey: k) { unk[k.stringValue] = v }
        }
        extra = unk
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(version, forKey: .version)
        try c.encode(answers, forKey: .answers)
        try c.encode(settings, forKey: .settings)
        if !extra.isEmpty {
            var dyn = encoder.container(keyedBy: DynamicCodingKey.self)
            for (k, v) in extra where !Self.knownKeys.contains(k) {
                try dyn.encode(v, forKey: DynamicCodingKey(k))
            }
        }
    }

    public static let empty = Bank()
}

/// Bounds shared with extension/src/bank.ts.
public enum Limits {
    public static let maxAnswers = 2000
    public static let maxValueChars = 10_000
    public static let maxLabels = 20
    public static let maxSignatures = 50
    public static let maxOptions = 200
    public static let maxDisabledHosts = 500
    public static let maxKeyChars = 200
    public static let reviewChars = 280
    /// Safety cap against memory exhaustion. Native messaging uses chunking over 750 KB.
    public static let maxBankBytes = 50_000_000
}

extension Bank {
    /// Compact JSON, as the store writes it and as the size cap measures it.
    public func encoded() throws -> Data {
        let enc = JSONEncoder()
        enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        return try enc.encode(self)
    }

    /// The bank as Foundation JSON objects, for replies that are not raw bytes (Safari).
    public func jsonObject() throws -> Any {
        try JSONSerialization.jsonObject(with: encoded())
    }
}

extension Answer {
    public func jsonObject() throws -> [String: Any] {
        let enc = JSONEncoder()
        enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let d = try enc.encode(self)
        return (try JSONSerialization.jsonObject(with: d) as? [String: Any]) ?? [:]
    }
}

/// ISO-8601 time in the same shape as JavaScript's `Date.toISOString()`.
public func isoNow(_ date: Date = Date()) -> String {
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    f.timeZone = TimeZone(identifier: "UTC")
    return f.string(from: date)
}
