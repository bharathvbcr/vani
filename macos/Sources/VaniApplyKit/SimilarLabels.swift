import Foundation

/// Two answers whose questions are worded alike, by key. `cos` is the score the
/// embedding model gave; `tier` is the model's own band for it, when it names one.
public struct SimilarPair: Equatable, Sendable {
    public var a: String
    public var b: String
    public var cos: Double
    public var tier: String?

    public init(a: String, b: String, cos: Double, tier: String? = nil) {
        self.a = a
        self.b = b
        self.cos = cos
        self.tier = tier
    }
}

/// What the similar-wording pass found. `unavailable` means the check did not run
/// (or its reply could not be trusted); it is never the same as "no duplicates".
public enum SimilarResult: Equatable, Sendable {
    case available([SimilarPair], model: String?)
    case unavailable(String)
}

/// Asks `vani answers similar --json` which of the bank's questions read alike.
/// Only keys and wordings go to the child on stdin; answer values never do.
public struct SimilarLabels: Sendable {
    public static let timeout: TimeInterval = 15
    static let maxOutputBytes = 8 << 20
    /// Pairs kept before the pass is judged too noisy to trust.
    static let maxPairs = 200_000

    public let vaniBinary: URL
    public let configPath: String?
    public let stateDir: String?
    let timeout: TimeInterval
    /// The vani agent's resident `vani answers serve` (SimilarResident.swift), asked first by the `similar` op; nil
    /// runs `vani answers similar` for each request (the Chrome host, the off switch, `find(in:)` always).
    public let resident: SimilarResident?

    public init(vaniBinary: URL, configPath: String? = nil, stateDir: String? = nil, timeout: TimeInterval = SimilarLabels.timeout,
                resident: SimilarResident? = nil) {
        self.vaniBinary = vaniBinary
        self.configPath = configPath
        self.stateDir = stateDir
        self.timeout = timeout
        self.resident = resident
    }

    struct Request {
        /// Distinct wordings, in a stable order.
        var texts: [String]
        /// The rows each wording belongs to.
        var owners: [[String]]

        var stdin: Data {
            let enc = JSONEncoder()
            enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
            return (try? enc.encode(Body(texts: texts))) ?? Data()
        }
        private struct Body: Encodable { let texts: [String] }
    }

    /// The keys and wordings of the rows a merge may touch (see Dedup.offered), at most 300 characters each.
    static func request(for bank: Bank) -> Request {
        var index: [String: Int] = [:]
        var req = Request(texts: [], owners: [])
        for a in bank.answers.values.filter({ Dedup.offered($0, settings: bank.settings) }).sorted(by: { $0.key < $1.key }) {
            for raw in [a.key] + a.labels {
                let t = prefixUTF16(raw, 300)
                if t.isEmpty { continue }
                if let i = index[t] {
                    if req.owners[i].last != a.key { req.owners[i].append(a.key) }
                } else {
                    index[t] = req.texts.count
                    req.texts.append(t)
                    req.owners.append([a.key])
                }
            }
        }
        return req
    }

    private struct Reply: Decodable {
        struct Pair: Decodable { let a: Int; let b: Int; let cos: Double; let tier: String? }
        let available: Bool
        let reason: String?
        let model: String?
        let pairs: [Pair]?
    }

    /// Blocks until the child exits or the timeout passes; call it off the main thread.
    public func find(in bank: Bank) -> SimilarResult {
        let req = Self.request(for: bank)
        if req.texts.count < 2 { return .available([], model: nil) }
        let reply: Reply
        do {
            reply = try VaniProcess.call(vaniBinary, ["answers", "similar", "--json"], configPath: configPath, stateDir: stateDir,
                                         input: req.stdin, timeout: timeout, maxOutputBytes: Self.maxOutputBytes,
                                         tooOld: "this vani predates similar-wording grouping")
        } catch {
            return .unavailable(String(describing: error))
        }
        guard reply.available else {
            return .unavailable(reply.reason.flatMap { $0.isEmpty ? nil : String($0.prefix(200)) } ?? "vani reported no reason")
        }
        guard let raw = reply.pairs else { return .unavailable("vani's reply had no pairs") }
        var out: [SimilarPair] = []
        var seen = Set<String>()
        for p in raw {
            guard p.a >= 0, p.b >= 0, p.a < req.texts.count, p.b < req.texts.count, p.a != p.b, p.cos.isFinite else {
                return .unavailable("vani's reply named a wording that was not sent")
            }
            for ka in req.owners[p.a] {
                for kb in req.owners[p.b] where ka != kb {
                    let (x, y) = ka < kb ? (ka, kb) : (kb, ka)
                    guard seen.insert("\(x)\u{1F}\(y)").inserted else { continue }
                    if out.count >= Self.maxPairs { return .unavailable("vani returned more than \(Self.maxPairs) similar pairs") }
                    out.append(SimilarPair(a: x, b: y, cos: p.cos, tier: p.tier))
                }
            }
        }
        return .available(out, model: reply.model.flatMap { $0.isEmpty ? nil : String($0.prefix(100)) })
    }
}

// MARK: - the `similar` native op

/// The `similar` native op: Fill asks the bundled `vani answers similar` (Tessl EmbeddingGemma, on this Mac) which of
/// its texts read alike, three ways (extension/src/similar.ts): a page's question labels against the saved wordings,
/// a field's label against the one other wording its id names, and one saved value against a field's options.
///
///   {"op":"similar","texts":[...],"split":k,"private":bool,"min_cos":x}
///     -> {"available":true,"pairs":[{"a","b","cos","tier"}]}     every pair has a < k <= b
///      | {"available":false,"reason":"..."}                      the check did not run: never "no pairs"
///      | {"error":"...","code":"bad_request"}
///   either reply also carries "timing":{"ms","via"[,"warm"]}, the vani call's own time (`Timing`)
///
/// Only pairs across `split` are compared. A `private` request (a saved value, never a label) is embedded without the
/// vector cache, so nothing of it is written to disk; a vani that does not say it honoured that is not trusted. The texts
/// go to vani's stdin and nowhere else, and nothing is logged. Safari's appex starts no process, so its
/// `XPCAgentClient` asks the agent, which runs the same `SimilarLabels`.
public enum SimilarOp {
    /// Texts per request: a page's labels and the saved wordings, or one value and a field's options.
    public static let maxTexts = 600
    public static let maxTextScalars = 300
    /// A real reply holds a few dozen pairs (labels at min_cos 0.95) or one per option. Past this the reply is refused.
    public static let maxPairs = 5000
    /// vani's own deadline (--timeout); the child is killed at `processSeconds`, and Safari's XPC wait covers both.
    public static let vaniSeconds = 5
    public static let processSeconds: TimeInterval = 7
    public static let xpcCallSeconds: TimeInterval = 9
    static let maxOutputBytes = 1 << 20

    public struct Request: Equatable, Sendable {
        public var texts: [String]
        public var split: Int
        public var isPrivate: Bool
        public var minCos: Double
    }

    /// A request off the page: 2..maxTexts texts of 1..maxTextScalars characters (not blank), a split inside them,
    /// a min_cos in 0...1, and a boolean `private`. Nil for anything else.
    public static func request(_ req: [String: Any]) -> Request? {
        guard let raw = req["texts"] as? [Any], (2...maxTexts).contains(raw.count) else { return nil }
        var texts: [String] = []
        for item in raw {
            guard let s = item as? String, s.utf8.count <= 4 * maxTextScalars,
                  (1...maxTextScalars).contains(s.unicodeScalars.count),
                  !s.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return nil }
            texts.append(s)
        }
        guard let split = exactInt(req["split"]), split >= 1, split < texts.count else { return nil }
        guard let p = req["private"] as? Bool, isBool(req["private"]) else { return nil }
        guard let m = req["min_cos"] as? Double, isNumber(req["min_cos"]), m.isFinite, (0...1).contains(m) else { return nil }
        return Request(texts: texts, split: split, isPrivate: p, minCos: m)
    }

    /// The request as JSON: vani's stdin, and the XPC payload the agent checks again.
    public static func data(_ r: Request) -> Data {
        let object: [String: Any] = ["texts": r.texts, "split": r.split, "private": r.isPrivate, "min_cos": r.minCos]
        return (try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys])) ?? Data()
    }

    /// The agent's reading of an XPC payload: the same checks as the page's request.
    public static func request(data: Data) -> Request? {
        guard data.count <= 1 << 20, let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else { return nil }
        return request(object)
    }

    /// The agent's answer to one XPC call: the request checked again, then the backend. An unreadable request is an
    /// error string; a check that could not run is an `available:false` reply.
    public static func agentReply(request data: Data, backend: SimilarBackend) -> (reply: Data?, error: String?) {
        guard let r = request(data: data) else { return (nil, "not a similar request (SimilarOp.request)") }
        guard let out = try? JSONSerialization.data(withJSONObject: backend.similar(r)) else { return (nil, "the reply could not be encoded") }
        return (out, nil)
    }

    public static func unavailable(_ reason: String) -> [String: Any] {
        ["available": false, "reason": String(reason.prefix(200))]
    }

    /// vani's reply (or the agent's) as the op's closed reply. Every pair must cross the split and name a sent text,
    /// a private request must come back marked private, and the split must be the one asked for: anything else is
    /// `available:false` with a reason, never a partial list.
    public static func checked(_ object: [String: Any], for r: Request) -> [String: Any] {
        guard let available = object["available"] as? Bool, isBool(object["available"]) else {
            return unavailable("vani's similar reply had no availability")
        }
        guard available else {
            return unavailable((object["reason"] as? String).flatMap { $0.isEmpty ? nil : $0 } ?? "vani reported no reason")
        }
        guard exactInt(object["split"]) == r.split else { return unavailable("this vani does not compare across a split; rebuild the app") }
        if r.isPrivate, object["private"] as? Bool != true || !isBool(object["private"]) {
            return unavailable("this vani cannot embed a private request; rebuild the app")
        }
        guard let raw = object["pairs"] as? [Any] else { return unavailable("vani's similar reply had no pairs") }
        guard raw.count <= maxPairs else { return unavailable("vani returned more than \(maxPairs) pairs") }
        var pairs: [[String: Any]] = []
        for item in raw {
            guard let p = item as? [String: Any], let a = exactInt(p["a"]), let b = exactInt(p["b"]),
                  a >= 0, a < r.split, b >= r.split, b < r.texts.count,
                  let cos = p["cos"] as? Double, isNumber(p["cos"]), cos.isFinite, (-1...1).contains(cos),
                  let tier = p["tier"] as? String, tier == "likely" || tier == "possible" else {
                return unavailable("vani's similar reply named a pair that was not asked for")
            }
            pairs.append(["a": a, "b": b, "cos": cos, "tier": tier])
        }
        // The split and privacy go back with the pairs, so a reply relayed by the agent passes this same check again.
        return ["available": true, "split": r.split, "private": r.isPrivate, "pairs": pairs]
    }

    /// An integer that JSON carried as one (not a Bool, not 1.5).
    static func exactInt(_ v: Any?) -> Int? {
        guard let n = v as? NSNumber, !isBool(n), CFNumberIsFloatType(n) == false else { return nil }
        return n.intValue
    }

    static func isBool(_ v: Any?) -> Bool {
        guard let n = v as? NSNumber else { return false }
        return CFGetTypeID(n) == CFBooleanGetTypeID()
    }

    static func isNumber(_ v: Any?) -> Bool {
        guard let n = v as? NSNumber else { return false }
        return !isBool(n)
    }

    /// How long one request spent in vani, as this process measured it, and what answered it. It rides on the op's reply
    /// as `"timing":{"ms","via"[,"warm"]}`; the extension's background reads it into the fill report (ms.similar) and
    /// strips it before the page sees the reply. Never in a log line.
    ///   oneshot   `vani answers similar` ran as a process of its own (it loads the model every time)
    ///   resident  the resident `vani answers serve` answered; `warm` is whether its model was already loaded
    ///   fallback  the resident process failed; the one-shot answered in what was left of the budget, or could not
    ///             (under `minFallbackSeconds` left: the check did not run)
    public struct Timing: Equatable, Sendable {
        public enum Via: String, Sendable { case oneshot, resident, fallback }
        public var ms: Int
        public var via: Via
        /// Only for `resident`.
        public var warm: Bool?

        /// The longest time a timing may carry (the fill report's MAX_MS).
        public static let maxMs = 600_000

        public init(ms: Int, via: Via, warm: Bool? = nil) {
            self.ms = min(max(0, ms), Self.maxMs)
            self.via = via
            self.warm = via == .resident ? (warm ?? false) : nil
        }

        /// The time from `start` to now, in whole milliseconds.
        public init(since start: DispatchTime, via: Via, warm: Bool? = nil) {
            let ns = DispatchTime.now().uptimeNanoseconds &- start.uptimeNanoseconds
            self.init(ms: Int(min(ns / 1_000_000, UInt64(Self.maxMs))), via: via, warm: warm)
        }

        /// A timing as a reply carries it, or nil for any other shape: an integer ms in 0...maxMs, a known via, and a
        /// boolean warm for the resident process only.
        public init?(_ any: Any?) {
            guard let o = any as? [String: Any], Set(o.keys).isSubset(of: ["ms", "via", "warm"]),
                  let ms = SimilarOp.exactInt(o["ms"]), (0...Self.maxMs).contains(ms),
                  let raw = o["via"] as? String, let via = Via(rawValue: raw) else { return nil }
            switch via {
            case .resident:
                guard let w = o["warm"] as? Bool, SimilarOp.isBool(o["warm"]) else { return nil }
                self.init(ms: ms, via: via, warm: w)
            case .oneshot, .fallback:
                guard o["warm"] == nil else { return nil }
                self.init(ms: ms, via: via)
            }
        }

        public var object: [String: Any] {
            var o: [String: Any] = ["ms": ms, "via": via.rawValue]
            if let warm { o["warm"] = warm }
            return o
        }
    }

    /// The reply with its timing.
    public static func timed(_ reply: [String: Any], _ t: Timing) -> [String: Any] {
        var r = reply
        r["timing"] = t.object
        return r
    }

    /// A reply relayed from the agent (Safari's route): `checked` again, with its timing kept when it is well formed and
    /// dropped otherwise. A refused reply keeps its timing too: the call still took that long.
    public static func relayed(_ object: [String: Any], for r: Request) -> [String: Any] {
        let out = checked(object, for: r)
        guard let t = Timing(object["timing"]) else { return out }
        return timed(out, t)
    }
}

/// Whatever answers a `similar` request: `SimilarLabels` where a process may be started (the Chrome host, the agent),
/// `XPCAgentClient` for Safari. The request is already checked; the reply is the op's closed reply.
public protocol SimilarBackend: Sendable {
    func similar(_ request: SimilarOp.Request) -> [String: Any]
}

extension SimilarLabels: SimilarBackend {
    /// Blocks until vani answers or `SimilarOp.processSeconds` pass; call it off the main thread. The reply carries the
    /// call's own time (`SimilarOp.Timing`), whatever it says: via oneshot without a resident; resident (with warm) when
    /// the resident process answered; fallback when it failed and the one-shot ran once in what was left of the same
    /// budget, or could not (under `minFallbackSeconds` left: the check did not run).
    public func similar(_ request: SimilarOp.Request) -> [String: Any] {
        let start = DispatchTime.now()
        let budget = min(timeout, SimilarOp.processSeconds)
        guard let resident else {
            let reply = oneShot(request, timeout: budget, vaniSeconds: SimilarOp.vaniSeconds)
            return SimilarOp.timed(reply, SimilarOp.Timing(since: start, via: .oneshot))
        }
        let hardLimit = start + budget
        let why: String
        switch resident.ask(request, vaniSeconds: SimilarOp.vaniSeconds, until: hardLimit) {
        case .answered(let object, let warm):
            return SimilarOp.timed(SimilarOp.checked(object, for: request), SimilarOp.Timing(since: start, via: .resident, warm: warm))
        case .failed(let reason):
            why = reason
        }
        let left = Double(Int64(hardLimit.uptimeNanoseconds) - Int64(DispatchTime.now().uptimeNanoseconds)) / 1e9
        guard left >= Self.minFallbackSeconds else {
            return SimilarOp.timed(SimilarOp.unavailable("\(why), and no time was left to run vani on its own"),
                                   SimilarOp.Timing(since: start, via: .fallback))
        }
        // vani's own deadline keeps the one-shot's 2 s of slack under the kill where the budget allows it.
        let vaniSeconds = max(1, min(SimilarOp.vaniSeconds, Int(left) - 2))
        let reply = oneShot(request, timeout: left, vaniSeconds: vaniSeconds)
        return SimilarOp.timed(reply, SimilarOp.Timing(since: start, via: .fallback))
    }

    /// The least time left in a request's budget for which the fallback one-shot is still started: vani's shortest
    /// deadline (`--timeout 1s`).
    static let minFallbackSeconds: Double = 1

    /// `vani answers similar` as a process of its own: `vaniSeconds` is vani's own deadline, `timeout` when it is killed.
    func oneShot(_ request: SimilarOp.Request, timeout: TimeInterval, vaniSeconds: Int) -> [String: Any] {
        let raw: Data
        do {
            raw = try VaniProcess.callRaw(vaniBinary, ["answers", "similar", "--json", "--timeout", "\(vaniSeconds)s"],
                                          configPath: configPath, stateDir: stateDir, input: SimilarOp.data(request),
                                          timeout: timeout, maxOutputBytes: SimilarOp.maxOutputBytes,
                                          tooOld: "this vani predates similar-wording grouping")
        } catch {
            return SimilarOp.unavailable(String(describing: error))
        }
        guard let object = (try? JSONSerialization.jsonObject(with: raw)) as? [String: Any] else {
            return SimilarOp.unavailable("vani's similar reply was not an object")
        }
        return SimilarOp.checked(object, for: request)
    }
}

/// A `similar` backend for settings that could not be read: every request is unavailable, with the reason.
struct RefusingSimilarBackend: SimilarBackend {
    let reason: String
    func similar(_ request: SimilarOp.Request) -> [String: Any] { SimilarOp.unavailable(reason) }
}

/// Safari's route: the agent runs vani. An agent that is not running, or predates this call, is
/// `available:false`, which the extension reads as "the check did not run".
extension XPCAgentClient: SimilarBackend {
    public func similar(_ request: SimilarOp.Request) -> [String: Any] {
        let r = call(timeout: SimilarOp.xpcCallSeconds) { agent, done, box in
            agent.similar(request: SimilarOp.data(request)) { data, error in
                if let data { box.set(["reply": data]) } else { box.set(["error": error ?? "the agent sent no result"]) }
                done.signal()
            }
        }
        guard let data = r["reply"] as? Data, let object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else {
            return SimilarOp.unavailable((r["error"] as? String).map { "the Vani Apply agent: \($0)" } ?? "the Vani Apply agent did not answer")
        }
        return SimilarOp.relayed(object, for: request)
    }
}
