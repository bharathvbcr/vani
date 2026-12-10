import Foundation

/// A bank refused as a whole: nothing is half-written.
public struct BankError: Error, Equatable, CustomStringConvertible {
    public let description: String
    /// The `code` of vani's `{"error", "code"}` reply when the failure came from one (`stale`,
    /// `busy`, ...); nil for every other failure. Callers that must tell a refusal apart match
    /// this, never `description`, which can echo the owner's own text.
    public let code: String?
    public init(_ description: String, code: String? = nil) {
        self.description = description
        self.code = code
    }
}

// A port of parseBank (extension/src/bank.ts), applied to every bank that
// reaches the store, whichever browser or the app sent it. Anything malformed
// is refused whole; a secret-classified answer is dropped and counted, so a
// hand-edited bank cannot smuggle in what capture refuses.

public enum BankValidator {
    public struct Result: Equatable {
        public let bank: Bank
        public let droppedSecret: Int
    }

    /// Validate a bank given as Foundation JSON objects (as JSONSerialization or Safari deliver it).
    public static func validate(_ raw: Any) throws -> Result {
        guard let r = raw as? [String: Any] else { throw BankError("bank is not an object") }
        guard let version = r["version"], isNumber(version), (version as? NSNumber)?.doubleValue == 1 else {
            throw BankError("bank version \(String(describing: r["version"] ?? "undefined")), want 1")
        }
        guard let answers = r["answers"] as? [String: Any] else { throw BankError("bank.answers is not an object") }
        if answers.count > Limits.maxAnswers {
            throw BankError("bank has \(answers.count) answers, max \(Limits.maxAnswers)")
        }

        var bank = Bank()
        if let s = r["settings"] as? [String: Any] {
            bank.settings.captureSelfId = isTrue(s["captureSelfId"])
            if let hosts = stringArray(s["disabledHosts"], cap: Limits.maxDisabledHosts) {
                bank.settings.disabledHosts = hosts
            }
        }

        var dropped = 0
        // Sorted so a refusal names the same answer every time.
        for key in answers.keys.sorted() {
            let quoted = String(String(reflecting: key).prefix(60))
            guard let a = answers[key] as? [String: Any], let k = a["key"] as? String, k == key,
                  key.utf16.count >= 2, key.utf16.count <= Limits.maxKeyChars else {
                throw BankError("answer \(quoted) is malformed")
            }
            guard let kindName = a["kind"] as? String, let kind = FieldKind(rawValue: kindName) else {
                throw BankError("answer \(key): unknown kind")
            }
            guard let value = stringArray(a["value"], cap: Limits.maxOptions),
                  let labels = stringArray(a["labels"], cap: Limits.maxLabels),
                  let signatures = stringArray(a["signatures"], cap: Limits.maxSignatures) else {
                throw BankError("answer \(key): value, labels or signatures malformed")
            }
            var polarity: String?
            if let rawPolarity = a["polarity"] {
                guard let p = rawPolarity as? String, p == "yes" || p == "no" else {
                    throw BankError("answer \(key): invalid polarity")
                }
                polarity = p
            }
            let sens = Classifier.classify(kind: kind, label: ([key] + labels).joined(separator: " "), name: "", autocomplete: "")
            if sens == .secret {
                dropped += 1
                continue
            }
            bank.answers[key] = Answer(
                key: key,
                labels: labels,
                kind: kind,
                value: value,
                sensitivity: sens,
                signatures: signatures,
                uses: count(a["uses"]),
                fills: count(a["fills"]),
                updatedAt: (a["updatedAt"] as? String).map { prefixUTF16($0, 40) } ?? "1970-01-01T00:00:00.000Z",
                review: isTrue(a["review"]),
                postingKey: (a["postingKey"] as? String).flatMap { key in
                    let trimmed = String(key.prefix(2048))
                    return trimmed.isEmpty ? nil : trimmed
                },
                polarity: polarity
            )
        }

        let size = try bank.encoded().count
        if size > Limits.maxBankBytes {
            throw BankError("answer bank is \(size) bytes, over the \(Limits.maxBankBytes)-byte limit; delete some answers")
        }
        return Result(bank: bank, droppedSecret: dropped)
    }

    /// Validate a bank given as JSON text (an import file).
    public static func validate(json: Data) throws -> Result {
        if json.count > Limits.maxBankBytes { throw BankError("bank file is larger than \(Limits.maxBankBytes) bytes") }
        let raw: Any
        do { raw = try JSONSerialization.jsonObject(with: json, options: [.fragmentsAllowed]) } catch {
            throw BankError("bank is not valid JSON")
        }
        return try validate(raw)
    }

    /// Validate a bank built in Swift (an edit made in the app) by the same rules.
    public static func validate(_ bank: Bank) throws -> Result {
        try validate(bank.jsonObject())
    }

    // JSONSerialization returns booleans as NSNumber too; JavaScript's
    // `=== true` and `=== 1` tell them apart, so this does as well.
    static func isBool(_ x: Any?) -> Bool {
        guard let n = x as? NSNumber else { return false }
        return CFGetTypeID(n) == CFBooleanGetTypeID()
    }

    static func isNumber(_ x: Any?) -> Bool { x is NSNumber && !isBool(x) }

    /// The one parser for an integer read from an untrusted message: an NSNumber that is not a Bool and
    /// is integral, finite and within Int range. 1.9 is nil, never 1; 1e300 and 2^64-1 are nil.
    static func strictInt(_ x: Any?) -> Int? {
        guard isNumber(x), let n = x as? NSNumber else { return nil }
        return Int(exactly: n)
    }

    static func isTrue(_ x: Any?) -> Bool { isBool(x) && (x as? NSNumber)?.boolValue == true }

    static func stringArray(_ x: Any?, cap: Int) -> [String]? {
        guard let arr = x as? [Any], arr.count <= cap else { return nil }
        var out: [String] = []
        out.reserveCapacity(arr.count)
        for item in arr {
            guard let s = item as? String, s.utf16.count <= Limits.maxValueChars else { return nil }
            out.append(s)
        }
        return out
    }

    /// Non-negative integers through `Int32.max`. Anything else is 0, including `Int32.max + 1`
    /// and an integer past `Number.MAX_SAFE_INTEGER`. Not clamped: a larger counter is not stored as `Int32.max`.
    static func count(_ x: Any?) -> Int {
        guard let n = strictInt(x), n >= 0, n <= Int(Int32.max) else { return 0 }
        return n
    }

    /// A non-negative integer JSON number that does not fit in Int32. `count` turns it into 0.
    /// Negatives, fractions and bools are false: those already become 0, which does fit.
    static func exceedsMirrorCounter(_ x: Any?) -> Bool {
        guard isNumber(x), let n = x as? NSNumber else { return false }
        if let exact = Int(exactly: n) { return exact > Int(Int32.max) }
        let d = n.doubleValue
        return d.isFinite && d > Double(Int32.max) && d == d.rounded(.towardZero)
    }
}
