import Foundation

/// Derives the minimal, normalized identifying-word artifact exported alongside `bank.json`
/// so the Go CLI and daemon can redact answer-bank identity terms without ever reading the
/// raw answer bank.
///
/// The derivation rules mirror `identifyingWords` in `extension/src/privacy.ts` and
/// `contactShaped` in `extension/src/legal.ts` so the browser extension and Go CLI share one
/// definition of what constitutes an identifying term.
public enum BankIdentifyingWords {
    public static let fileName = "bank-identifying-words.json"
    public static let version = 1
    public static let maxIdent = 2000
    public static let maxIdentChars = 200
    public static let minIdentChars = 3

    private static let maxPersonalRunes = 1000
    private static let maxLineReadRunes = 20_000
    private static let readStep = maxPersonalRunes / 2

    public struct Artifact: Codable, Equatable, Sendable {
        public let v: Int
        public let overflow: Bool
        public let words: [String]

        public init(v: Int = BankIdentifyingWords.version, overflow: Bool, words: [String]) {
            self.v = v
            self.overflow = overflow
            self.words = words
        }
    }

    private static let contactKinds: Set<FieldKind> = [.email, .tel, .url]

    private static let ownNameQualifiers: Set<String> = [
        "first", "last", "given", "family", "middle", "full", "legal", "preferred", "additional", "your",
    ]
    private static let ownNameWords: Set<String> = [
        "surname", "forename", "nickname", "firstname", "lastname", "fullname",
    ]
    private static let nameWords: Set<String> = ["name", "names", "username"]
    private static let otherParty: Set<String> = [
        "contact", "emergency", "reference", "referee", "referrer", "referring", "referral", "employee", "employer",
        "manager", "supervisor", "recruiter", "spouse", "partner", "parent", "guardian", "mother", "father", "relative",
        "friend", "company", "school", "university", "college", "institution", "organisation", "organization",
        "position", "role", "job", "title", "file", "document", "user", "username", "login",
    ]

    private static let contactDetailRE = try! NSRegularExpression(
        pattern: #"^(?:(?:your|my|primary|secondary|personal|home|current|mailing|permanent|residential|billing|work|business|preferred|legal|contact|alternate|main|what|is|the|please|enter|provide|a|an|optional|required) )*(?:e ?mail|emails|contact number|(?:phone|telephone|tel|mobile|cell|cellphone|fax)|(?:street )?address|street|(?:zip|postal)(?: (?:or )?(?:zip|postal))?(?: ?code)?|(?:post|pin) ?code|linked ?in|git ?hub|git ?lab|twitter|instagram|facebook|mastodon|bluesky|skype|telegram|whatsapp|discord|handle|contact (?:info|information|details?)|web ?site|personal site|homepage|home page|portfolio|url|link|links)(?: (?:optional|required|number|no|phone|handle|address|url|link|profile|page|account|national|line ?[0-9]|[0-9]))*$"#
    )
    private static let asidesRE = try! NSRegularExpression(pattern: #"\([^)]*\)|\[[^\]]*\]"#)
    private static let emailShapeRE = try! NSRegularExpression(pattern: #"[^\s@]+@[^\s@]+\.[^\s@]+"#)
    private static let urlShapeRE = try! NSRegularExpression(pattern: #"(?i)\b(https?://|www\.)"#)
    private static let phoneShapeRE = try! NSRegularExpression(pattern: #"\+\s*\d(?:[\s().-]*\d){5,}|\d(?:[\s().-]*\d){9,}|\b\d{3}[\s.-]\d{4}\b"#)

    private static func isMark(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .nonspacingMark, .spacingMark, .enclosingMark:
            return true
        default:
            return false
        }
    }

    private static func isLetter(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .uppercaseLetter, .lowercaseLetter, .titlecaseLetter, .modifierLetter, .otherLetter:
            return true
        default:
            return false
        }
    }

    private static func isNumber(_ scalar: Unicode.Scalar) -> Bool {
        switch scalar.properties.generalCategory {
        case .decimalNumber, .letterNumber, .otherNumber:
            return true
        default:
            return false
        }
    }

    /// Lowercase NFKD words of `s`, combining marks dropped, separated by single ASCII spaces.
    static func words(_ s: String) -> String {
        let folded = s.decomposedStringWithCompatibilityMapping
        var stripped = String.UnicodeScalarView()
        stripped.reserveCapacity(folded.unicodeScalars.count)
        for scalar in folded.unicodeScalars where !isMark(scalar) {
            stripped.append(scalar)
        }
        let lowered = String(stripped).lowercased()
        var out = String.UnicodeScalarView()
        out.reserveCapacity(lowered.unicodeScalars.count)
        var inSpace = true
        for scalar in lowered.unicodeScalars {
            if isLetter(scalar) || isNumber(scalar) {
                out.append(scalar)
                inSpace = false
            } else if !inSpace {
                out.append(" ")
                inSpace = true
            }
        }
        if out.last == " " {
            out.removeLast()
        }
        return String(out)
    }

    private static func wordsOf(_ w: String) -> [String] {
        let n = words(w)
        if n.isEmpty { return [] }
        return n.split(separator: " ").map(String.init)
    }

    private static func matches(_ re: NSRegularExpression, _ s: String) -> Bool {
        let range = NSRange(s.startIndex..<s.endIndex, in: s)
        return re.firstMatch(in: s, options: [], range: range) != nil
    }

    /// Whether a wording names the applicant's own name (`extension/src/privacy.ts:ownNameWording`).
    static func ownNameWording(_ w: String) -> Bool {
        let ps = wordsOf(w)
        if ps.contains(where: { otherParty.contains($0) }) { return false }
        if ps.count == 1 && ps[0] == "name" { return true }
        if ps.contains(where: { ownNameWords.contains($0) }) { return true }
        return ps.contains(where: { $0 == "name" || $0 == "names" })
            && ps.contains(where: { ownNameQualifiers.contains($0) })
    }

    /// Whether a wording names the applicant's own name or contact detail (`extension/src/privacy.ts:identifyingWording`).
    static func identifyingWording(_ w: String) -> Bool {
        let ps = wordsOf(w)
        if ps.contains(where: { nameWords.contains($0) || ownNameWords.contains($0) }) {
            return ownNameWording(w)
        }
        let range = NSRange(w.startIndex..<w.endIndex, in: w)
        let stripped = asidesRE.stringByReplacingMatches(in: w, options: [], range: range, withTemplate: " ")
        return matches(contactDetailRE, words(stripped))
    }

    private static func personalShapeWindow(_ s: String) -> Bool {
        matches(emailShapeRE, s) || matches(urlShapeRE, s) || matches(phoneShapeRE, s)
    }

    /// Whether `s` has an email, URL, or phone shape (`extension/src/legal.ts:contactShaped`).
    static func contactShaped(_ s: String) -> Bool {
        let scalars = Array(s.unicodeScalars)
        if scalars.count <= maxPersonalRunes {
            return personalShapeWindow(s)
        }
        if scalars.count > maxLineReadRunes {
            return true
        }
        var start = 0
        while true {
            let end = min(start + maxPersonalRunes, scalars.count)
            let window = String(String.UnicodeScalarView(scalars[start..<end]))
            if personalShapeWindow(window) {
                return true
            }
            if end == scalars.count {
                return false
            }
            start += readStep
        }
    }

    private static func identifyingAnswer(_ a: Answer) -> Bool {
        if a.sensitivity == .secret { return false }
        if contactKinds.contains(a.kind) || a.value.contains(where: contactShaped) {
            return true
        }
        let wordings = [a.key] + a.labels
        return wordings.contains(where: identifyingWording)
    }

    /// Derive the minimal identifying-words artifact from `bank`.
    /// Never includes raw secrets or non-identifying form responses.
    public static func derive(from bank: Bank) -> Artifact {
        var seen = Set<String>()
        var overflow = false

        func add(_ raw: String) {
            if overflow { return }
            var w = words(raw)
            if w.count > maxIdentChars {
                let prefix = String(w.prefix(maxIdentChars))
                guard let lastSpace = prefix.lastIndex(of: " ") else {
                    overflow = true
                    return
                }
                let cutLen = prefix.distance(from: prefix.startIndex, to: lastSpace)
                if cutLen < minIdentChars {
                    overflow = true
                    return
                }
                w = String(prefix[..<lastSpace])
            }
            if w.count < minIdentChars || seen.contains(w) { return }
            if seen.count >= maxIdent {
                overflow = true
                return
            }
            seen.insert(w)
        }

        // Deterministic traversal order over answers.
        for key in bank.answers.keys.sorted() {
            guard let a = bank.answers[key], identifyingAnswer(a) else { continue }
            let named = ([a.key] + a.labels).contains(where: ownNameWording)
            for v in a.value {
                add(v)
                if named && v.count <= 60 {
                    for part in wordsOf(v) {
                        if part.unicodeScalars.count >= minIdentChars && part.unicodeScalars.allSatisfy(isLetter) {
                            add(part)
                        }
                    }
                }
            }
        }

        if overflow {
            return Artifact(v: version, overflow: true, words: [])
        }
        let sorted = seen.sorted { lhs, rhs in
            if lhs.count != rhs.count { return lhs.count > rhs.count }
            return lhs < rhs
        }
        return Artifact(v: version, overflow: false, words: sorted)
    }
}
