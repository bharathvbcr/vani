import Foundation

/// A JSON value as the control protocol carries it.
public enum DemoValue: Equatable, Sendable {
    case null, bool(Bool), number(Double), string(String), array([DemoValue]), object([String: DemoValue])

    public init?(_ raw: Any) {
        switch raw {
        case is NSNull: self = .null
        case let s as String: self = .string(s)
        case let n as NSNumber:
            if CFGetTypeID(n) == CFBooleanGetTypeID() { self = .bool(n.boolValue); return }
            guard n.doubleValue.isFinite else { return nil }
            self = .number(n.doubleValue)
        case let a as [Any]:
            var out: [DemoValue] = []
            for e in a { guard let v = DemoValue(e) else { return nil }; out.append(v) }
            self = .array(out)
        case let o as [String: Any]:
            var out: [String: DemoValue] = [:]
            for (k, e) in o { guard let v = DemoValue(e) else { return nil }; out[k] = v }
            self = .object(out)
        default: return nil
        }
    }

    public var json: Any {
        switch self {
        case .null: NSNull()
        case let .bool(b): b
        case let .number(n): Int(exactly: n) ?? n
        case let .string(s): s
        case let .array(a): a.map(\.json)
        case let .object(o): o.mapValues(\.json)
        }
    }

    public var string: String? { if case let .string(s) = self { s } else { nil } }
    public var bool: Bool? { if case let .bool(b) = self { b } else { nil } }
    public var number: Double? { if case let .number(n) = self { n } else { nil } }
}

public enum DemoCode: String, Sendable {
    case badRequest = "bad_request", unknownOp = "unknown_op", unknownSurface = "unknown_surface",
         unknownControl = "unknown_control", badValue = "bad_value", notAvailable = "not_available",
         timeout, busy, io, recorder, `internal`
}

public struct DemoFailure: Error, Equatable, Sendable {
    public let code: DemoCode
    public let message: String
    public init(_ code: DemoCode, _ message: String) { self.code = code; self.message = message }
}

public struct DemoRequest: Equatable, Sendable {
    /// Echoed as sent: a number or a string; null when the line had none that could be read.
    public var id: DemoValue
    public var op: String
    public var args: [String: DemoValue]

    public init(id: DemoValue = .null, op: String, args: [String: DemoValue] = [:]) {
        self.id = id
        self.op = op
        self.args = args
    }

    public static let maxLineBytes = 64 * 1024

    /// One request line. The id is kept in a failure when it could be read, so the caller can match the error.
    public static func parse(_ line: Data) -> Result<DemoRequest, DemoBadLine> {
        guard line.count <= maxLineBytes else { return .failure(DemoBadLine("the line is longer than \(maxLineBytes) bytes")) }
        guard let raw = try? JSONSerialization.jsonObject(with: line), case let .object(o)? = DemoValue(raw) else {
            return .failure(DemoBadLine("the line is not a JSON object"))
        }
        var id = DemoValue.null
        switch o["id"] {
        case nil, .null?: break
        case let .number(n)?: id = .number(n)
        case let .string(s)? where s.utf8.count <= 128: id = .string(s)
        default: return .failure(DemoBadLine("id must be a number or a short string"))
        }
        if let extra = o.keys.filter({ !["id", "op", "args"].contains($0) }).min() {
            return .failure(DemoBadLine("unknown field \(extra.prefix(40))", id: id))
        }
        guard let op = o["op"]?.string, !op.isEmpty, op.utf8.count <= 64 else { return .failure(DemoBadLine("op is missing", id: id)) }
        switch o["args"] {
        case nil, .null?: return .success(DemoRequest(id: id, op: op))
        case let .object(args)?: return .success(DemoRequest(id: id, op: op, args: args))
        default: return .failure(DemoBadLine("args must be an object", id: id))
        }
    }
}

public struct DemoBadLine: Error, Equatable, Sendable {
    public let message: String
    public let id: DemoValue
    init(_ message: String, id: DemoValue = .null) { self.message = message; self.id = id }
}

public enum DemoReply {
    /// One reply line, newline included.
    public static func line(id: DemoValue, _ result: Result<DemoValue, DemoFailure>) -> Data {
        var o: [String: Any] = ["id": id.json]
        switch result {
        case let .success(v): o["ok"] = true; o["result"] = v.json
        case let .failure(f): o["ok"] = false; o["code"] = f.code.rawValue; o["error"] = f.message
        }
        // Built from DemoValue only, so it always encodes; the fallback keeps the caller from waiting on nothing.
        var data = (try? JSONSerialization.data(withJSONObject: o, options: [.sortedKeys, .withoutEscapingSlashes]))
            ?? Data(#"{"id":null,"ok":false,"code":"internal","error":"the reply could not be encoded"}"#.utf8)
        data.append(0x0A)
        return data
    }
}

/// Splits a byte stream into lines without ever holding more than one line's limit.
struct DemoLineReader {
    enum Item: Equatable { case line(Data), tooLong }
    let limit: Int
    private var buffer = Data()
    private var skipping = false

    init(limit: Int = DemoRequest.maxLineBytes) { self.limit = limit }

    mutating func feed(_ bytes: Data) -> [Item] {
        var out: [Item] = []
        var rest = bytes[...]
        while let nl = rest.firstIndex(of: 0x0A) {
            take(rest[..<nl], &out)
            if skipping { skipping = false } else {
                if buffer.last == 0x0D { buffer.removeLast() }
                if !buffer.isEmpty { out.append(.line(buffer)) }
            }
            buffer = Data()
            rest = rest[rest.index(after: nl)...]
        }
        take(rest, &out)
        return out
    }

    private mutating func take(_ part: Data.SubSequence, _ out: inout [Item]) {
        guard !skipping else { return }
        if buffer.count + part.count > limit {
            out.append(.tooLong)
            skipping = true
            buffer = Data()
        } else {
            buffer.append(contentsOf: part)
        }
    }
}
