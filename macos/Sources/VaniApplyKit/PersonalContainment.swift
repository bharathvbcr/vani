import Foundation

// Swift port of extension/src/privacy.ts, extension/src/legal.ts (personal wording/shape),
// and autocompleteKey from extension/src/normalize.ts. Pinned to
// extension/test/vectors/personal-containment.json so Swift, TypeScript, and Go stay in lockstep.

public enum PersonalContainment {
    public static let identOverflow = "\u{0000}overflow"
    public static let maxIdent = 2000
    public static let maxIdentChars = 200
    public static let minIdentChars = 3
    public static let maxLabelRunes = 1000
    public static let maxLineReadRunes = 20_000
    private static let readStep = maxLabelRunes / 2

    public static let contactKinds: Set<String> = ["email", "tel", "url"]

    private static let answerKeyByJarvis: [String: String] = [
        "given_name": "first name",
        "family_name": "last name",
        "email": "email",
        "phone": "phone",
        "city": "city",
        "country": "country",
        "linkedin": "linkedin",
        "github": "github",
        "website": "website",
    ]

    private static let jarvisContactKinds: [String: FieldKind] = [
        "email": .email,
        "phone": .tel,
        "linkedin": .url,
        "github": .url,
        "website": .url,
    ]

    private static let autocompleteKeys: [String: String] = [
        "given-name": "first name",
        "family-name": "last name",
        "additional-name": "middle name",
        "name": "full name",
        "email": "email",
        "tel": "phone",
        "tel-national": "phone",
        "street-address": "street address",
        "address-line1": "street address",
        "address-line2": "address line 2",
        "address-level2": "city",
        "address-level1": "state",
        "postal-code": "postal code",
        "country": "country",
        "country-name": "country",
        "organization": "current company",
        "organization-title": "current title",
        "url": "website",
    ]

    private static let ownNameQualifiers: Set<String> = [
        "first", "last", "given", "family", "middle", "full", "legal", "preferred", "additional", "your",
    ]
    private static let ownNameWords: Set<String> = [
        "surname", "forename", "nickname", "firstname", "lastname", "fullname",
    ]
    private static let nameWords: Set<String> = [
        "name", "names", "username",
    ]
    private static let otherParty: Set<String> = [
        "contact", "emergency", "reference", "referee", "referrer", "referring", "referral", "employee", "employer",
        "manager", "supervisor", "recruiter", "spouse", "partner", "parent", "guardian", "mother", "father", "relative",
        "friend", "company", "school", "university", "college", "institution", "organisation", "organization",
        "position", "role", "job", "title", "file", "document", "user", "username", "login",
    ]

    private static func regex(_ pattern: String, _ options: NSRegularExpression.Options = []) -> NSRegularExpression {
        do { return try NSRegularExpression(pattern: pattern, options: options) } catch {
            preconditionFailure("invalid built-in pattern \(pattern): \(error)")
        }
    }

    private static let wbStart = "(?<![A-Za-z0-9_])"
    private static let wbEnd = "(?![A-Za-z0-9_])"

    private static let camelBreakRE = regex(#"([\p{Ll}\p{Nd}])(\p{Lu})"#)
    private static let asidesRE = regex(#"\([^)]*\)|\[[^\]]*\]"#)
    private static let separatorsRE = regex(#"[_.-]"#)

    private static let residenceRE = regex(
        #"(?:^| )(?:where (?:do|did) you (?:currently )?(?:live|reside)|where (?:are|were) you (?:currently )?(?:located|based|living|residing)|where you (?:currently )?(?:live|reside)|where (?:you ll|youll|you will|will you) (?:be )?(?:work|working|based)(?: from)?|address from which you|(?:your|current) (?:current )?(?:location|residence)|(?:city|state|country|place|county|province|region) of residence|home ?town|current city)(?: |$)"#
    )

    private static let contactDetailRE = regex(
        #"^(?:(?:your|my|primary|secondary|personal|home|current|mailing|permanent|residential|billing|work|business|preferred|legal|contact|alternate|main|what|is|the|please|enter|provide|a|an|optional|required) )*(?:e ?mail|emails|contact number|(?:phone|telephone|tel|mobile|cell|cellphone|fax)|(?:street )?address|street|(?:zip|postal)(?: (?:or )?(?:zip|postal))?(?: ?code)?|(?:post|pin) ?code|linked ?in|git ?hub|git ?lab|twitter|instagram|facebook|mastodon|bluesky|skype|telegram|whatsapp|discord|handle|contact (?:info|information|details?)|web ?site|personal site|homepage|home page|portfolio|url|link|links)(?: (?:optional|required|number|no|phone|handle|address|url|link|profile|page|account|national|line ?[0-9]|[0-9]))*\z"#
    )

    // Guard and personal patterns matching extension/src/legal.ts (FIELDTRIAGE_GUARD and FIELDTRIAGE_PERSONAL)
    // with ASCII word boundaries so ICU's Unicode \b never diverges from JS/Go.
    private static let guardREs: [NSRegularExpression] = [
        regex(
            wbStart + #"(visa|sponsor(ship)?|work(ing)? ?authori[sz]ation|authori[sz]ed to work|right to work|work rights|citizens?|citizenship|nationality|nationals|national of|immigration|work permit|green card|permanent residen(t|ts|ce|cy)|(eligible|eligibility|legally entitled) to work|legally (entitled|permitted|allowed|authori[sz]ed|eligible|able)|u\.? ?s\.? ?persons?|employment (authori[sz]ation|eligibility)|h-?1b|h-?4|l-?1|tn status|f[- ]?1 (visa|student|status))"# + wbEnd,
            [.caseInsensitive]
        ),
        regex(wbStart + "(OPT|CPT)" + wbEnd),
        regex(
            wbStart + #"(gender|sex|sexual|sexuality|(fe)?male|race|racial|ethnic(ity|al)?|hispanic|latin[oax]|veterans?|vets?|military|armed forces|uniformed services|disability|disabilit(y|ies)|disabled|handicap(ped)?|medical (condition|history)|health (condition|status)|sexual orientation|lgbt[A-Za-z0-9_]*|queer|gay|lesbian|bisexual|non-?binary|cisgender|transgender|african[- ]american|caucasian|native american|alaska(n)? native|american indian|pacific islander|native hawaiian|indigenous|asian|age|religio(n|us)|pronouns?|criminal|convict(ed|ion|ions)?|marital|marital status)"# + wbEnd
                + "|" + wbStart + #"(over|under|above|below|older than|younger than|at least|age) (16|18|21|40|55|62|65)"# + wbEnd
                + "|" + wbStart + #"(16|18|21|40|55|62|65) ?(\+|or (older|over|above|younger|under|more)|years old|years of age)"#
                + #"|(^|[,/(]|"# + wbStart + #"or) ?(black|white)"# + wbEnd + #" ?($|[,/)]|"# + wbStart + "or" + wbEnd + ")",
            [.caseInsensitive]
        ),
        regex(
            wbStart + #"(agree|agreement|arbitrat[A-Za-z0-9_]*|consent|acknowledg[A-Za-z0-9_]*|certify|terms (and|&) conditions|privacy (notice|policy)|ai policy)"# + wbEnd,
            [.caseInsensitive]
        ),
        regex(
            wbStart + #"(date of birth|birth ?date|dob|national origin|pregnan[A-Za-z0-9_]*|felony|arrest(ed|s)?|social security|ssn|passport)"# + wbEnd,
            [.caseInsensitive]
        ),
    ]

    private static let personalWordsRE = regex(
        wbStart + #"(e-?mails?|phones?|mobile|cell|cellphone|tel|telephone|fax|contact|address|street|city|town|state|province|county|country|region|location|zip|zipcode|postal|postcode|linkedin|github|gitlab|twitter|website|portfolio|url|urls|link|links|names?|surname|firstname|lastname|fullname|username|nickname|initials|signature)"# + wbEnd,
        [.caseInsensitive]
    )

    private static let emailShapeRE = regex(#"[^\s@]+@[^\s@]+\.[^\s@]+"#)
    private static let urlShapeRE = regex(wbStart + #"(https?://|www\.)"#, [.caseInsensitive])
    private static let phoneShapeRE = regex(#"\+\s*[0-9](?:[\s().-]*[0-9]){5,}|[0-9](?:[\s().-]*[0-9]){9,}|"# + wbStart + #"[0-9]{3}[\s.-][0-9]{4}"# + wbEnd)

    private static let latinScriptRE = regex(#"\p{Script=Latin}"#)
    private static let lookalikeScriptRE = regex(#"[\p{Script=Cyrillic}\p{Script=Greek}\p{Script=Armenian}\p{Script=Cherokee}\p{Script=Coptic}\p{Script=Georgian}]"#)

    private static func matches(_ re: NSRegularExpression, _ s: String) -> Bool {
        re.firstMatch(in: s, range: NSRange(location: 0, length: (s as NSString).length)) != nil
    }

    private static func replace(_ re: NSRegularExpression, in s: String, with template: String) -> String {
        re.stringByReplacingMatches(in: s, range: NSRange(location: 0, length: (s as NSString).length), withTemplate: template)
    }

    private static func isLetter(_ u: Unicode.Scalar) -> Bool {
        switch u.properties.generalCategory {
        case .uppercaseLetter, .lowercaseLetter, .titlecaseLetter, .modifierLetter, .otherLetter:
            return true
        default:
            return false
        }
    }

    private static func isLetterOrNumber(_ u: Unicode.Scalar) -> Bool {
        if isLetter(u) { return true }
        switch u.properties.generalCategory {
        case .decimalNumber, .letterNumber, .otherNumber:
            return true
        default:
            return false
        }
    }

    private static func isLettersAtLeast3(_ s: String) -> Bool {
        let scalars = s.unicodeScalars
        return scalars.count >= 3 && scalars.allSatisfy(isLetter)
    }

    /// A machine name's camelCase read as words ("streetAddress" -> "street Address").
    public static func camelWords(_ w: String) -> String {
        replace(camelBreakRE, in: w, with: "$1 $2")
    }

    /// Lowercase words of s, NFKD-folded with combining marks dropped, one space apart.
    public static func words(_ s: String) -> String {
        let nfkd = s.decomposedStringWithCompatibilityMapping
        var stripped = String.UnicodeScalarView()
        stripped.reserveCapacity(nfkd.unicodeScalars.count)
        for u in nfkd.unicodeScalars {
            let cat = u.properties.generalCategory
            if cat == .nonspacingMark || cat == .spacingMark || cat == .enclosingMark { continue }
            stripped.append(u)
        }
        let lowered = String(stripped).lowercased()
        var out = String.UnicodeScalarView()
        out.reserveCapacity(lowered.unicodeScalars.count)
        var gap = false
        for u in lowered.unicodeScalars {
            if !isLetterOrNumber(u) {
                gap = true
                continue
            }
            if gap && !out.isEmpty { out.append(" ") }
            gap = false
            out.append(u)
        }
        return String(out)
    }

    public static func wordsOf(_ w: String) -> [String] {
        let folded = words(w)
        return folded.isEmpty ? [] : folded.split(separator: " ").map(String.init)
    }

    /// The canonical key an autocomplete attribute implies, or "".
    public static func autocompleteKey(_ autocomplete: String) -> String {
        let parts = autocomplete.trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()
            .split(whereSeparator: { $0.isWhitespace })
        guard let last = parts.last else { return "" }
        return autocompleteKeys[String(last)] ?? ""
    }

    /// Whether a wording asks where the applicant lives or is based.
    public static func residenceWording(_ w: String) -> Bool {
        matches(residenceRE, words(camelWords(w)))
    }

    /// Whether a wording names the applicant's own name.
    public static func ownNameWording(_ w: String) -> Bool {
        let ps = wordsOf(w)
        if ps.contains(where: otherParty.contains) { return false }
        if ps.count == 1 && ps[0] == "name" { return true }
        if ps.contains(where: ownNameWords.contains) { return true }
        return ps.contains(where: { $0 == "name" || $0 == "names" }) && ps.contains(where: ownNameQualifiers.contains)
    }

    /// Whether one wording of an answer makes its value searchable inside other text.
    public static func identifyingWording(_ w: String) -> Bool {
        let ps = wordsOf(w)
        if ps.contains(where: { nameWords.contains($0) || ownNameWords.contains($0) }) {
            return ownNameWording(w)
        }
        return matches(contactDetailRE, words(replace(asidesRE, in: w, with: " ")))
    }

    private static func mixedScript(_ s: String) -> Bool {
        var latin = false
        var other = false
        for u in s.unicodeScalars {
            let ch = String(u)
            if matches(latinScriptRE, ch) {
                latin = true
            } else if matches(lookalikeScriptRE, ch) {
                other = true
            } else if !isLetterOrNumber(u) {
                latin = false
                other = false
                continue
            }
            if latin && other { return true }
        }
        return false
    }

    private static func readable(_ s: String) -> Bool {
        s.unicodeScalars.count <= maxLabelRunes
    }

    /// Whether a wording names a guarded subject (work auth, self-ID, consent, broader) or mixes scripts.
    public static func sensitiveWording(_ s: String) -> Bool {
        guard readable(s) else { return true }
        if mixedScript(s) { return true }
        let variants = [s, replace(separatorsRE, in: s, with: " "), Classifier.normalizeLabel(s)]
        return variants.contains { t in guardREs.contains { matches($0, t) } }
    }

    /// Whether a label, key, or wording names personal data.
    public static func personalWording(_ s: String) -> Bool {
        guard readable(s), !sensitiveWording(s) else { return true }
        let variants = [s, replace(separatorsRE, in: s, with: " "), Classifier.normalizeLabel(s)]
        return variants.contains { matches(personalWordsRE, $0) }
    }

    /// Whether text is shaped like an email address, web address, or phone number (or unreadable).
    public static func personalShape(_ s: String) -> Bool {
        guard readable(s) else { return true }
        return matches(emailShapeRE, s) || matches(urlShapeRE, s) || matches(phoneShapeRE, s)
    }

    /// personalShape without the web address (matching fieldtriage.ContactShape).
    public static func contactNumberShape(_ s: String) -> Bool {
        guard readable(s) else { return true }
        return matches(emailShapeRE, s) || matches(phoneShapeRE, s)
    }

    private static func windowed(_ s: String, shape: (String) -> Bool) -> Bool {
        let scalars = Array(s.unicodeScalars)
        if scalars.count <= maxLabelRunes { return shape(s) }
        if scalars.count > maxLineReadRunes { return true }
        var start = 0
        while true {
            let end = min(start + maxLabelRunes, scalars.count)
            let window = String(String.UnicodeScalarView(scalars[start..<end]))
            if shape(window) { return true }
            if end == scalars.count { return false }
            start += readStep
        }
    }

    public static func contactShaped(_ s: String) -> Bool {
        windowed(s, shape: personalShape)
    }

    public static func contactToken(_ s: String) -> Bool {
        windowed(s, shape: contactNumberShape)
    }

    private static func identifyingAnswer(_ a: Answer) -> Bool {
        if contactKinds.contains(a.kind.rawValue) || a.value.contains(where: contactShaped) { return true }
        return ([a.key] + a.labels).contains(where: identifyingWording)
    }

    /// Slice w to the last ASCII space within maxIdentChars UTF-16 code units, or nil if none >= minIdentChars.
    private static func cutToWordBoundary(_ w: String) -> String? {
        let u = Array(w.utf16)
        guard u.count > maxIdentChars else { return w }
        var cut = -1
        for i in stride(from: maxIdentChars, through: 0, by: -1) where u[i] == 0x20 {
            cut = i
            break
        }
        guard cut >= minIdentChars else { return nil }
        return String(decoding: u[0..<cut], as: UTF16.self)
    }

    /// Identifying values as normalized whole-word tokens, longest first, or [identOverflow] on cap/unbreakable overflow.
    public static func identifyingWords(answers: [Answer]) -> [String] {
        var out = Set<String>()
        var overflow = false
        func add(_ s: String) {
            var w = words(s)
            if w.utf16.count > maxIdentChars {
                guard let cut = cutToWordBoundary(w) else { overflow = true; return }
                w = cut
            }
            if w.utf16.count < minIdentChars || out.contains(w) { return }
            if out.count >= maxIdent { overflow = true; return }
            out.insert(w)
        }
        for a in answers {
            guard identifyingAnswer(a) else { continue }
            let named = ([a.key] + a.labels).contains(where: ownNameWording)
            for v in a.value {
                add(v)
                if named && v.utf16.count <= 60 {
                    for p in wordsOf(v) where isLettersAtLeast3(p) {
                        add(p)
                    }
                }
            }
        }
        if overflow { return [identOverflow] }
        return out.sorted {
            if $0.utf16.count != $1.utf16.count { return $0.utf16.count > $1.utf16.count }
            return $0 < $1
        }
    }

    /// Local-only personal answers synthesized from Jarvis contacts; never persisted or returned to content frames.
    public static func jarvisContactAnswers(_ contacts: [String: String]) -> [Answer] {
        var out: [Answer] = []
        for jarvisKey in contacts.keys.sorted() {
            guard let raw = contacts[jarvisKey], !raw.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { continue }
            let key = answerKeyByJarvis[jarvisKey] ?? jarvisKey
            let kind = jarvisContactKinds[jarvisKey] ?? .text
            out.append(Answer(key: key, labels: [key], kind: kind, value: [raw], sensitivity: .standard,
                              signatures: [], uses: 0, fills: 0, updatedAt: "", review: false))
        }
        return out
    }

    /// Identifying words extracted from a bank and optional Jarvis contacts.
    public static func bankIdentifyingWords(bank: Bank?, contacts: [String: String] = [:]) -> [String] {
        let bankAnswers = bank.map { Array($0.answers.values) } ?? []
        let jarvisAnswers = jarvisContactAnswers(contacts)
        if bankAnswers.isEmpty && jarvisAnswers.isEmpty { return [] }
        return identifyingWords(answers: bankAnswers + jarvisAnswers)
    }

    /// Whether text holds one of the identifying words as a whole word, in any case (fails closed on identOverflow).
    public static func holdsIdentifying(_ text: String, idents: [String]) -> Bool {
        if idents.isEmpty { return false }
        if idents.contains(identOverflow) {
            return !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
        let t = " \(words(text)) "
        return idents.contains { t.contains(" \($0) ") }
    }

    /// Whether a text carries any personal wording, residence wording, contact shape, or identifying value.
    public static func personalSignal(_ text: String, idents: [String]) -> Bool {
        if text.isEmpty { return false }
        return personalWording(text) || residenceWording(text) || personalShape(text) || holdsIdentifying(text, idents: idents)
    }

    /// Whether a key or wording leaks: contact shape or identifying word.
    public static func leaksNamed(_ s: String, idents: [String]) -> Bool {
        personalShape(s) || holdsIdentifying(s, idents: idents)
    }

    /// Whether any string leaks: identifying word or email/phone token.
    public static func leaks(_ s: String, idents: [String]) -> Bool {
        holdsIdentifying(s, idents: idents) || contactToken(s)
    }

    /// Scrub posting description line by line against identifying words and contact tokens.
    public static func scrubPostingLines(_ description: String, idents: [String]) -> String {
        let normalized = description.trimmingCharacters(in: .whitespacesAndNewlines)
            .replacingOccurrences(of: "\r\n", with: "\n")
            .replacingOccurrences(of: "\r", with: "\n")
        return normalized
            .split(separator: "\n", omittingEmptySubsequences: false)
            .map(String.init)
            .filter { line in !leaks(line, idents: idents) }
            .joined(separator: "\n")
    }
}
