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
    /// Dual-reads Bank v1 (deterministically migrating to v2) and Bank v2.
    public static func validate(_ raw: Any) throws -> Result {
        guard let r = raw as? [String: Any] else { throw BankError("bank is not an object") }
        guard let versionRaw = r["version"], let version = strictInt(versionRaw), version == 1 || version == 2 else {
            throw BankError("bank version \(String(describing: r["version"] ?? "undefined")), want 1 or 2")
        }
        let isV1 = version == 1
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
        // Sorted so a refusal and v1 -> v2 migration are deterministic every time.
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
            let sens = Classifier.classify(kind: kind, label: ([key] + labels).joined(separator: " "), name: "", autocomplete: "")
            if sens == .secret {
                dropped += 1
                continue
            }

            var section: String? = nil
            var entryIndex: Int? = nil
            if !isV1 {
                if let rawSection = a["section"] {
                    guard let s = rawSection as? String, s.utf16.count <= 64 else {
                        throw BankError("answer \(key): section malformed")
                    }
                    let normSec = canonicalSection(s)
                    if !normSec.isEmpty { section = normSec }
                }
                if let rawEntry = a["entryIndex"] {
                    guard let n = strictInt(rawEntry), n >= 1, n <= 99 else {
                        throw BankError("answer \(key): entryIndex malformed")
                    }
                    entryIndex = n
                }
                if let parsed = parseStructuredKey(key) {
                    if section == nil && !parsed.section.isEmpty { section = canonicalSection(parsed.section) }
                    if entryIndex == nil { entryIndex = parsed.entryIndex }
                }
            }

            var answer = Answer(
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
                section: section,
                entryIndex: entryIndex
            )
            if isV1 {
                answer = migrateV1Answer(answer)
            }
            if let existing = bank.answers[answer.key] {
                bank.answers[answer.key] = mergeMigratedAnswer(existing, answer)
            } else {
                bank.answers[answer.key] = answer
            }
        }

        let size = try bank.encoded().count
        if size > Limits.maxBankBytes {
            throw BankError("answer bank is \(size) bytes, over the \(Limits.maxBankBytes)-byte limit; delete some answers")
        }
        return Result(bank: bank, droppedSecret: dropped)
    }

    // MARK: - Bank v2 Structured Keys & v1 Migration (parity with extension/src/sections.ts & bank.ts)

    private static let structuredKeyRE = try! NSRegularExpression(pattern: #"^([a-z0-9_]*)#(\d{1,2})\|(.*)$"#)
    private static let v1MarkRE = try! NSRegularExpression(pattern: #"(?:^| )vani section (\d{1,2})$"#)
    private static let v1LegacyMarkRE = try! NSRegularExpression(pattern: #"(?:^| )section (\d{1,2})$"#)
    private static let stripMarkRE = try! NSRegularExpression(pattern: #"\s*\(?\s*vani\s+section\s+\d{1,2}\s*\)?\s*$"#, options: [.caseInsensitive])

    private static let sectionAliases: [(String, NSRegularExpression)] = [
        ("work_experience", try! NSRegularExpression(pattern: #"\b(work\s+experience|employment\s+history|employment|professional\s+experience|career\s+history|job\s+history|work\s+history|experience|positions?|jobs?|employers?)\b"#)),
        ("education", try! NSRegularExpression(pattern: #"\b(education|academic\s+(background|history)|schooling|schools?|degrees?|universit(y|ies)|colleges?)\b"#)),
        ("languages", try! NSRegularExpression(pattern: #"\b(languages?|language\s+(skills|proficiency))\b"#)),
        ("certifications", try! NSRegularExpression(pattern: #"\b(certifications?|certificates?|licenses?|credentials?)\b"#)),
        ("websites", try! NSRegularExpression(pattern: #"\b(websites?|social\s+links?|online\s+profiles?|portfolio\s+links?|links?|urls?)\b"#)),
        ("projects", try! NSRegularExpression(pattern: #"\b(projects?|publications?|research|portfolio)\b"#)),
        ("references", try! NSRegularExpression(pattern: #"\b(references?|professional\s+references?)\b"#)),
        ("skills", try! NSRegularExpression(pattern: #"\b(skills?|competencies)\b"#)),
        ("awards", try! NSRegularExpression(pattern: #"\b(awards?|honors?|honours?|achievements?)\b"#)),
        ("volunteer", try! NSRegularExpression(pattern: #"\b(volunteer(ing)?|community\s+service)\b"#)),
    ]

    public static func canonicalSection(_ raw: String) -> String {
        var cleaned = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if cleaned.lowercased().hasSuffix("-section") {
            cleaned = String(cleaned.dropLast(8))
        }
        cleaned = cleaned.replacingOccurrences(of: #"[-_]+"#, with: " ", options: .regularExpression)
        cleaned = cleaned.replacingOccurrences(of: #"\s+\d+$"#, with: "", options: .regularExpression)
        let norm = Classifier.normalizeLabel(cleaned)
        if norm.isEmpty { return "" }
        let ns = norm as NSString
        let range = NSRange(location: 0, length: ns.length)
        for (canon, re) in sectionAliases {
            if re.firstMatch(in: norm, range: range) != nil { return canon }
        }
        let slug = norm.replacingOccurrences(of: #"\s+"#, with: "_", options: .regularExpression)
        return String(slug.prefix(40)).trimmingCharacters(in: CharacterSet(charactersIn: "_"))
    }

    public static func stripEntryMark(_ label: String) -> String {
        var s = label
        for _ in 0..<4 {
            let ns = s as NSString
            let next = stripMarkRE.stringByReplacingMatches(in: s, range: NSRange(location: 0, length: ns.length), withTemplate: "")
            if next == s { break }
            s = next
        }
        return s
    }

    public static func structuredKey(section: String, entryIndex: Int, baseLabel: String) -> String {
        let sec = canonicalSection(section)
        let n = min(max(entryIndex, 1), 99)
        let base = Classifier.normalizeLabel(stripEntryMark(baseLabel))
        if base.isEmpty { return "" }
        if sec.isEmpty && n <= 1 { return prefixUTF16(base, Limits.maxKeyChars) }
        let prefix = sec.isEmpty ? "#\(n)|" : "\(sec)#\(n)|"
        let maxBase = max(1, Limits.maxKeyChars - prefix.utf16.count)
        let clipped = prefixUTF16(base, maxBase).trimmingCharacters(in: .whitespaces)
        return "\(prefix)\(clipped)"
    }

    public static func parseStructuredKey(_ key: String) -> (section: String, entryIndex: Int, baseLabel: String)? {
        let ns = key as NSString
        guard let m = structuredKeyRE.firstMatch(in: key, range: NSRange(location: 0, length: ns.length)),
              let n = Int(ns.substring(with: m.range(at: 2))), n >= 1 else { return nil }
        return (ns.substring(with: m.range(at: 1)), n, ns.substring(with: m.range(at: 3)))
    }

    static func parseV1EntryMarker(_ normalized: String) -> (base: String, n: Int)? {
        let ns = normalized as NSString
        let full = NSRange(location: 0, length: ns.length)
        if let m = v1MarkRE.firstMatch(in: normalized, range: full),
           let n = Int(ns.substring(with: m.range(at: 1))), n >= 2 {
            return (ns.substring(to: m.range.location).trimmingCharacters(in: .whitespaces), n)
        }
        if let lm = v1LegacyMarkRE.firstMatch(in: normalized, range: full),
           let n = Int(ns.substring(with: lm.range(at: 1))), n >= 2 {
            return (ns.substring(to: lm.range.location).trimmingCharacters(in: .whitespaces), n)
        }
        return nil
    }

    public static func migrateV1Answer(_ ans: Answer) -> Answer {
        guard let marker = parseV1EntryMarker(ans.key), marker.base.utf16.count >= 2 else { return ans }
        let newKey = structuredKey(section: "", entryIndex: marker.n, baseLabel: marker.base)
        var cleanLabels: [String] = []
        for l in ans.labels {
            let norm = Classifier.normalizeLabel(l)
            let clean: String
            if let lm = parseV1EntryMarker(norm), lm.base.utf16.count >= 2 {
                clean = lm.base
            } else {
                clean = Classifier.normalizeLabel(stripEntryMark(l))
            }
            if !clean.isEmpty && !cleanLabels.contains(clean) {
                cleanLabels.append(clean)
                if cleanLabels.count > Limits.maxLabels { cleanLabels.removeFirst() }
            }
        }
        if cleanLabels.isEmpty { cleanLabels = [marker.base] }
        var out = ans
        out.key = newKey
        out.labels = cleanLabels
        out.entryIndex = marker.n
        return out
    }

    private static func mergeMigratedAnswer(_ existing: Answer, _ incoming: Answer) -> Answer {
        let incomingWins = incoming.updatedAt > existing.updatedAt
            || (incoming.updatedAt == existing.updatedAt && incoming.uses > existing.uses)
        var win = incomingWins ? incoming : existing
        let lose = incomingWins ? existing : incoming
        for l in lose.labels where !l.isEmpty && !win.labels.contains(l) {
            win.labels.append(l)
            if win.labels.count > Limits.maxLabels { win.labels.removeFirst() }
        }
        for s in lose.signatures where !s.isEmpty && !win.signatures.contains(s) {
            win.signatures.append(s)
            if win.signatures.count > Limits.maxSignatures { win.signatures.removeFirst() }
        }
        win.uses = max(win.uses, lose.uses)
        win.fills = max(win.fills, lose.fills)
        return win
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
