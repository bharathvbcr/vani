import Foundation

/// A Sendable, Equatable, Codable representation of an arbitrary JSON value,
/// used to preserve unknown fields written by newer releases across N <-> N-1
/// load/save cycles without losing data or breaking Swift 6 concurrency checks.
public enum AnyJSONValue: Codable, Equatable, Sendable {
    case null
    case bool(Bool)
    case int(Int64)
    case double(Double)
    case string(String)
    case array([AnyJSONValue])
    case object([String: AnyJSONValue])

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let b = try? container.decode(Bool.self) {
            self = .bool(b)
        } else if let i = try? container.decode(Int64.self) {
            self = .int(i)
        } else if let d = try? container.decode(Double.self) {
            self = .double(d)
        } else if let s = try? container.decode(String.self) {
            self = .string(s)
        } else if let arr = try? container.decode([AnyJSONValue].self) {
            self = .array(arr)
        } else if let obj = try? container.decode([String: AnyJSONValue].self) {
            self = .object(obj)
        } else {
            throw DecodingError.dataCorruptedError(in: container, debugDescription: "Unsupported JSON value")
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .null:
            try container.encodeNil()
        case .bool(let b):
            try container.encode(b)
        case .int(let i):
            try container.encode(i)
        case .double(let d):
            try container.encode(d)
        case .string(let s):
            try container.encode(s)
        case .array(let arr):
            try container.encode(arr)
        case .object(let obj):
            try container.encode(obj)
        }
    }

    /// Converts a Foundation JSON object (from JSONSerialization) into `AnyJSONValue`.
    public static func fromFoundation(_ raw: Any) -> AnyJSONValue? {
        if raw is NSNull { return .null }
        if let n = raw as? NSNumber {
            if CFGetTypeID(n) == CFBooleanGetTypeID() {
                return .bool(n.boolValue)
            }
            if let exact = Int64(exactly: n) {
                return .int(exact)
            }
            let d = n.doubleValue
            return d.isFinite ? .double(d) : nil
        }
        if let s = raw as? String { return .string(s) }
        if let arr = raw as? [Any] {
            var out: [AnyJSONValue] = []
            out.reserveCapacity(arr.count)
            for item in arr {
                guard let v = fromFoundation(item) else { return nil }
                out.append(v)
            }
            return .array(out)
        }
        if let dict = raw as? [String: Any] {
            var out: [String: AnyJSONValue] = [:]
            out.reserveCapacity(dict.count)
            for (k, v) in dict {
                guard let converted = fromFoundation(v) else { return nil }
                out[k] = converted
            }
            return .object(out)
        }
        return nil
    }

    /// Extracts all keys from a Foundation JSON dictionary not present in `known`.
    public static func extractUnknown(from dict: [String: Any], excluding known: Set<String>) -> [String: AnyJSONValue] {
        var out: [String: AnyJSONValue] = [:]
        for (k, v) in dict where !known.contains(k) {
            if let converted = fromFoundation(v) {
                out[k] = converted
            }
        }
        return out
    }
}

/// Dynamic string coding key for decoding and encoding unknown JSON object fields.
public struct DynamicCodingKey: CodingKey, Hashable, Sendable {
    public var stringValue: String
    public var intValue: Int?

    public init?(stringValue: String) {
        self.stringValue = stringValue
        self.intValue = nil
    }

    public init?(intValue: Int) {
        self.stringValue = String(intValue)
        self.intValue = intValue
    }

    public init(_ stringValue: String) {
        self.stringValue = stringValue
        self.intValue = nil
    }
}
