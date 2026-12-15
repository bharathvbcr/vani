import Foundation

// The per-job resume key. `pageKey` is the Swift twin of extension/src/applied.ts
// pageKey (and of internal/joburl.Normalize): scheme, host, path and the job-naming
// query parameters. `postingKey` is the twin of applied.ts postingKey, which is the
// key a resume is stored under. On Workday one posting has several routes, so they
// fold to one key; everywhere else postingKey is pageKey unchanged.
//
// Foundation's URL normalises paths and default ports differently from the WHATWG
// parser the extension uses, so this is a small parser of its own. The shared cases
// are extension/test/vectors/joburl.json.

public enum ResumePageKey {
    public static let maxBytes = 2048

    private static let idParams = ["gh_jid", "jid", "job_id", "jobid", "req_id", "career_job_req_id", "jobId", "currentJobId"]
    /// idParams before LinkedIn's currentJobId joined them (#621). The historical builders (legacyPostingKey,
    /// oldSwiftPostingKey) use it, so a resume bound under a LinkedIn search page's bare key is still read as the
    /// shared legacy key it is (ambiguousLegacyMatches), never mistaken for this page's own key.
    private static let historicalIdParams = idParams.filter { $0 != "currentJobId" }
    private static let idValue = #"^[A-Za-z0-9_-]{1,64}$"#
    private static let boardValue = #"^[A-Za-z0-9_-]{1,100}$"#
    private static let tokenValue = #"^[0-9]{1,20}$"#
    private static let localeValue = #"^[a-z]{2}-[A-Z]{2}$"#
    private static let sharedHost = #"^wd[0-9]{1,3}\.myworkdaysite\.com$"#

    /// Scheme, host, path and the job-naming parameters, or nil. A Greenhouse embedded
    /// form is the posting it embeds.
    public static func pageKey(_ raw: String) -> String? {
        pageKey(raw, decoding: false, params: idParams)
    }

    /// pageKey, with `decoding` reproducing the normalizer the Mac app had before 44a2e9fb (normalizePath) and
    /// `params` the job-naming parameters kept (historicalIdParams for the historical keys).
    private static func pageKey(_ raw: String, decoding: Bool, params: [String]) -> String? {
        guard raw.utf16.count <= maxBytes, raw.utf8.count <= maxBytes else { return nil }
        let s = trim(raw)
        guard !s.isEmpty, !refused(s), hasHTTPHost(s), let parts = split(s) else { return nil }
        var host = parts.host
        if host == "job-boards.greenhouse.io" {
            host = "boards.greenhouse.io"
        } else if host == "job-boards.eu.greenhouse.io" {
            host = "boards.eu.greenhouse.io"
        }
        let path = normalizePath(parts.path, decoding: decoding)
        let hostPort = parts.port.map { "\(host):\($0)" } ?? host
        if hostPort == "boards.greenhouse.io" || hostPort == "boards.eu.greenhouse.io", path == "/embed/job_app" {
            let q = formMap(parts.query)
            let board = q["for"] ?? ""
            let token = q["token"] ?? ""
            if matches(board, boardValue), matches(token, tokenValue) {
                return "\(parts.scheme)://\(hostPort)/\(board)/jobs/\(token)"
            }
        }
        let q = formMap(parts.query)
        var kept: [String] = []
        for name in params {
            if let v = q[name], matches(v, idValue) { kept.append("\(name)=\(v)") }
        }
        let query = kept.isEmpty ? "" : "?" + kept.joined(separator: "&")
        return "\(parts.scheme)://\(hostPort)\(path)\(query)"
    }

    private static let workdayGeoPostalPrefixes: Set<String> = [
        "AL", "AK", "AZ", "AR", "CA", "CO", "CT", "DE", "DC", "FL", "GA", "HI",
        "ID", "IL", "IN", "IA", "KS", "KY", "LA", "ME", "MD", "MA", "MI", "MN",
        "MS", "MO", "MT", "NE", "NV", "NH", "NJ", "NM", "NY", "NC", "ND", "OH",
        "OK", "OR", "PA", "RI", "SC", "SD", "TN", "TX", "UT", "VT", "VA", "WA",
        "WV", "WI", "WY", "PR",
        "US", "FR", "IT", "ES", "SE", "FI", "PL", "MX", "BR", "KR", "TH", "MY",
        "PK", "UA", "TR", "GR", "HR", "EE", "LT", "SK", "CZ", "TW",
    ]

    /// Whether an intermediate Workday path segment (between /job or /details and
    /// the final slug) carries a requisition or posting identifier, excluding
    /// location tokens (city names, state/country codes, postal codes). Mirrors
    /// internal/joburl.WorkdaySegmentIsID and applied.ts workdaySegmentIsID.
    private static func workdaySegmentIsID(_ seg: String) -> Bool {
        let bytes = Array(seg.utf8)
        let n = bytes.count
        guard n >= 4, n <= 64 else { return false }
        if n == 36, bytes[8] == 45, bytes[13] == 45, bytes[18] == 45, bytes[23] == 45 {
            var digits = 0
            var ok = true
            for i in 0..<n {
                if i == 8 || i == 13 || i == 18 || i == 23 { continue }
                let b = bytes[i]
                if b >= 48 && b <= 57 {
                    digits += 1
                } else if (b >= 65 && b <= 70) || (b >= 97 && b <= 102) {
                    // hex
                } else {
                    ok = false
                    break
                }
            }
            if ok && digits > 0 { return true }
        }
        if bytes.allSatisfy({ $0 >= 48 && $0 <= 57 }) {
            return n >= 6
        }
        var i = 0
        while i < n, bytes[i] >= 65, bytes[i] <= 90 { i += 1 }
        guard i >= 1, i <= 4, i < n else { return false }
        let prefix = String(decoding: bytes[0..<i], as: UTF8.self)
        var sep: UInt8 = 0
        if bytes[i] == 45 || bytes[i] == 95 {
            sep = bytes[i]
            i += 1
        }
        let d1Start = i
        while i < n, bytes[i] >= 48, bytes[i] <= 57 { i += 1 }
        let d1 = i - d1Start
        if (sep != 0 && d1 < 2) || (sep == 0 && d1 < 3) { return false }
        var s2Len = 0
        var s2AllDigits = true
        var sep2: UInt8 = 0
        if i < n {
            guard bytes[i] == 45 || bytes[i] == 95 else { return false }
            sep2 = bytes[i]
            i += 1
            let s2Start = i
            while i < n, (bytes[i] >= 48 && bytes[i] <= 57) || (bytes[i] >= 65 && bytes[i] <= 90) {
                if bytes[i] < 48 || bytes[i] > 57 {
                    s2AllDigits = false
                }
                i += 1
            }
            s2Len = i - s2Start
            guard s2Len >= 1, s2Len <= 6, i == n else { return false }
        }
        if prefix.count == 2, sep == 45, d1 == 5, (s2Len == 0 || (sep2 == 45 && s2AllDigits && s2Len == 4)),
           workdayGeoPostalPrefixes.contains(prefix) {
            return false
        }
        return true
    }

    /// One escaped path segment with its percent-encoded unreserved characters (RFC 3986
    /// 2.3: ALPHA, DIGIT, "-", ".", "_", "~") decoded and the hex of every escape it keeps
    /// upper-cased, so JR%2D1001 and JR-1001 are one segment to the ID check and to the
    /// key, while an encoded "/", "," or "%" stays encoded. Mirrors
    /// internal/joburl.canonicalSegment and applied.ts canonicalSegment.
    static func canonicalSegment(_ seg: String) -> String {
        let bytes = Array(seg.utf8)
        guard bytes.contains(37) else { return seg }
        var out: [UInt8] = []
        out.reserveCapacity(bytes.count)
        var i = 0
        while i < bytes.count {
            if bytes[i] == 37, i + 2 < bytes.count, let hi = hexValue(bytes[i + 1]), let lo = hexValue(bytes[i + 2]) {
                let c = hi << 4 | lo
                if unreserved(c) {
                    out.append(c)
                } else {
                    out.append(37)
                    out.append(contentsOf: String(format: "%02X", c).utf8)
                }
                i += 3
                continue
            }
            out.append(bytes[i])
            i += 1
        }
        return String(decoding: out, as: UTF8.self)
    }

    private static func hexValue(_ b: UInt8) -> UInt8? {
        switch b {
        case 48...57: return b - 48
        case 65...70: return b - 55
        case 97...102: return b - 87
        default: return nil
        }
    }

    private static func unreserved(_ c: UInt8) -> Bool {
        (c >= 65 && c <= 90) || (c >= 97 && c <= 122) || (c >= 48 && c <= 57) || c == 45 || c == 46 || c == 95 || c == 126
    }

    /// One key per posting. The pageKey string itself when the page is not a Workday
    /// or LinkedIn posting, so a caller can compare it without a second serialisation.
    public static func postingKey(_ raw: String) -> String? {
        guard let page = pageKey(raw) else { return nil }
        if let p = workdayPosting(page, canonical: true) {
            var kept = p.posting.dropLast().filter { workdaySegmentIsID($0) }
            kept.append(p.slug)
            return "\(p.base)/\(kept.joined(separator: "/"))\(p.query)"
        }
        if let li = linkedInPosting(page) {
            return li
        }
        return page
    }

    /// The postingKey main computed before Workday ID segments and job-naming queries were kept
    /// (5e6e8e0e): scheme://host/site/job/Title_ID, nothing else. Twin of applied.ts legacyPostingKey;
    /// vectors: legacy_posting_cases in extension/test/vectors/joburl.json. Resumes saved before then
    /// are bound under it, so it is read as a fallback and never written: same-title requisitions shared it.
    public static func legacyPostingKey(_ raw: String) -> String? {
        guard let page = pageKey(raw, decoding: false, params: historicalIdParams) else { return nil }
        guard let p = workdayPosting(page, canonical: false) else { return page }
        return "\(p.base)/\(p.slug)"
    }

    /// The posting key the Mac app itself wrote before 44a2e9fb, whose normalizer percent-decoded every path
    /// escape: .../JR-1001/Engineer%2DII was bound under .../job/Engineer-II, and /a%2Db under /a-b. Neither
    /// postingKey nor legacyPostingKey (main's extension key, which kept %2D) reads those bindings, so
    /// ResumeStore.match tries this only when unambiguous, and ambiguousLegacyMatches surfaces it separately.
    /// Read only, never written: the extension never computes it.
    public static func oldSwiftPostingKey(_ raw: String) -> String? {
        guard let page = pageKey(raw, decoding: true, params: historicalIdParams) else { return nil }
        guard let p = workdayPosting(page, canonical: false, decoding: true) else { return page }
        return "\(p.base)/\(p.slug)"
    }

    /// `key` with each path segment canonical (`canonicalSegment`), the rest as written: how a legacy key,
    /// which kept the escapes its page used (`legacyPostingKey`) or decoded them (`oldSwiftPostingKey`),
    /// compares with a current `postingKey`. Mirrors `applied.ts canonicalKeyPath`.
    public static func canonicalKeyPath(_ key: String) -> String {
        guard key.contains("%"), let parts = split(key) else { return key }
        let segs = parts.path.split(separator: "/", omittingEmptySubsequences: false).map { canonicalSegment(String($0)) }
        let path = segs.joined(separator: "/")
        let hostPort = parts.port.map { "\(parts.host):\($0)" } ?? parts.host
        let query = parts.query.isEmpty ? "" : "?\(parts.query)"
        return "\(parts.scheme)://\(hostPort)\(path)\(query)"
    }

    /// Whether `legacy` is an unambiguous spelling of `current`: no Workday requisition ID segments or
    /// job-naming query parameters were stripped and only percent-encoding differs, or it is a LinkedIn key from
    /// before the routes folded that names this posting's ID itself (`/jobs/view/<slug>-<id>` folds to `current`;
    /// a shared search key names none). Mirrors `resume.ts sameIdentityMainEraKey`.
    public static func isUnambiguousLegacyKey(_ legacy: String, for current: String) -> Bool {
        legacy == current || canonicalKeyPath(legacy) == canonicalKeyPath(current) || linkedInPosting(legacy) == current
    }

    /// A Workday posting page's parts (`base` is scheme://host/site/job), or nil for any other page.
    /// `canonical` applies canonicalSegment to each segment (postingKey); legacyPostingKey passes
    /// false so it reproduces main's key, which kept a segment's escapes as the page wrote them.
    private static func workdayPosting(_ page: String, canonical: Bool, decoding: Bool = false) -> (base: String, posting: [String], slug: String, query: String)? {
        guard let parts = split(page) else { return nil }
        let shared = matches(parts.host, sharedHost)
        guard shared || parts.host.hasSuffix(".myworkdayjobs.com") else { return nil }
        // Main's legacy key took the segments as the page spelled them; the current key canonicalizes their escapes.
        var segs = normalizePath(parts.path, decoding: decoding).split(separator: "/", omittingEmptySubsequences: true).map(String.init)
        if canonical { segs = segs.map(canonicalSegment) }
        if let first = segs.first, matches(first, localeValue) { segs.removeFirst() }
        let site: String
        if shared {
            guard segs.count >= 3, segs[0] == "recruiting" else { return nil }
            site = segs[0...2].joined(separator: "/")
            segs = Array(segs.dropFirst(3))
        } else {
            guard let first = segs.first else { return nil }
            site = first
            segs.removeFirst()
        }
        guard let kind = segs.first, kind == "job" || kind == "details" else { return nil }
        let rest = Array(segs.dropFirst())
        let cut = rest.firstIndex { $0.lowercased() == "apply" } ?? rest.count
        let posting = Array(rest.prefix(cut))
        guard let slug = posting.last, !slug.isEmpty else { return nil }
        let hostPort = parts.port.map { "\(parts.host):\($0)" } ?? parts.host
        let query = parts.query.isEmpty ? "" : "?\(parts.query)"
        return ("\(parts.scheme)://\(hostPort)/\(site)/job", posting, slug, query)
    }

    /// Fold a normalised LinkedIn posting URL to `scheme://www.linkedin.com[:port]/jobs/view/<id>`.
    /// Mirrors `internal/joburl.LinkedInPosting` and `applied.ts linkedInPosting`.
    private static func linkedInPosting(_ page: String) -> String? {
        guard let parts = split(page), isLinkedInHost(parts.host) else { return nil }
        let segs = parts.path.split(separator: "/", omittingEmptySubsequences: true).map(String.init)
        var id: String?
        if segs.count >= 3, segs[0].lowercased() == "jobs", segs[1].lowercased() == "view" {
            id = extractLinkedInViewID(segs[2])
        }
        if id == nil, !parts.query.isEmpty {
            let q = formMap(parts.query)
            if let cur = q["currentJobId"], isLinkedInJobID(cur) {
                id = cur
            }
        }
        guard let jobID = id else { return nil }
        let hostPort = parts.port.map { "www.linkedin.com:\($0)" } ?? "www.linkedin.com"
        return "\(parts.scheme)://\(hostPort)/jobs/view/\(jobID)"
    }

    private static func isLinkedInHost(_ host: String) -> Bool {
        host == "linkedin.com" || (host.count > 13 && !host.hasPrefix(".") && host.hasSuffix(".linkedin.com"))
    }

    private static func extractLinkedInViewID(_ seg: String) -> String? {
        let cand: String
        if let dash = seg.lastIndex(of: "-") {
            cand = String(seg[seg.index(after: dash)...])
        } else {
            cand = seg
        }
        return isLinkedInJobID(cand) ? cand : nil
    }

    private static func isLinkedInJobID(_ s: String) -> Bool {
        let bytes = Array(s.utf8)
        guard bytes.count >= 5, bytes.count <= 20 else { return false }
        return bytes.allSatisfy { $0 >= 48 && $0 <= 57 }
    }

    // MARK: - Parsing

    private struct Parts {
        var scheme: String
        var host: String
        var port: Int?
        var path: String
        var query: String
    }

    /// JS `String.prototype.trim`: WhiteSpace, line terminators and U+FEFF.
    private static func trim(_ s: String) -> String {
        var set = CharacterSet.whitespacesAndNewlines
        set.insert(charactersIn: "\u{FEFF}")
        return s.trimmingCharacters(in: set)
    }

    /// The characters applied.ts refuses before it parses: whitespace, controls, `<`, `>` and `\`.
    private static func refused(_ s: String) -> Bool {
        s.unicodeScalars.contains { scalar in
            if scalar == "<" || scalar == ">" || scalar == "\\" { return true }
            if scalar.value <= 0x1f || (scalar.value >= 0x7f && scalar.value <= 0x9f) { return true }
            return CharacterSet.whitespacesAndNewlines.contains(scalar) || scalar == "\u{00A0}" || scalar == "\u{FEFF}"
        }
    }

    /// `https?://` plus one character that can start a host.
    private static func hasHTTPHost(_ s: String) -> Bool {
        guard let range = s.range(of: #"^https?://"#, options: [.regularExpression, .caseInsensitive]) else { return false }
        guard let c = s[range.upperBound...].first else { return false }
        return c != "/" && c != "?" && c != "#" && !c.isWhitespace
    }

    private static func split(_ s: String) -> Parts? {
        guard let marker = s.range(of: "://") else { return nil }
        let scheme = s[..<marker.lowerBound].lowercased()
        guard scheme == "http" || scheme == "https" else { return nil }
        var rest = s[marker.upperBound...]
        if let hash = rest.firstIndex(of: "#") { rest = rest[..<hash] }
        let query: String
        if let q = rest.firstIndex(of: "?") {
            query = String(rest[rest.index(after: q)...])
            rest = rest[..<q]
        } else {
            query = ""
        }
        let authority: String
        let path: String
        if let slash = rest.firstIndex(of: "/") {
            authority = String(rest[..<slash])
            path = String(rest[slash...])
        } else {
            authority = String(rest)
            path = ""
        }
        var auth = authority
        if let at = auth.lastIndex(of: "@") { auth = String(auth[auth.index(after: at)...]) }
        let hostRaw: String
        let port: Int?
        if auth.hasPrefix("[") {
            guard let end = auth.firstIndex(of: "]") else { return nil }
            hostRaw = String(auth[...end])
            let after = auth[auth.index(after: end)...]
            if after.isEmpty {
                port = nil
            } else if after.hasPrefix(":"), let n = portNumber(String(after.dropFirst())) {
                port = n
            } else {
                return nil
            }
        } else if let colon = auth.lastIndex(of: ":") {
            hostRaw = String(auth[..<colon])
            guard let n = portNumber(String(auth[auth.index(after: colon)...])) else { return nil }
            port = n
        } else {
            hostRaw = auth
            port = nil
        }
        var host = hostRaw.lowercased()
        while host.hasSuffix(".") { host.removeLast() }
        guard !host.isEmpty else { return nil }
        let standard = scheme == "https" ? 443 : 80
        return Parts(scheme: scheme, host: host, port: port == standard ? nil : port, path: path, query: query)
    }

    private static func portNumber(_ s: String) -> Int? {
        guard !s.isEmpty, s.allSatisfy(\.isNumber), let n = Int(s), n <= 65535 else { return nil }
        return n
    }

    /// WHATWG path serialisation, then the extension's own slash collapse and trailing-slash strip.
    /// `decoding` is the normalizer before 44a2e9fb, kept for oldSwiftPostingKey only: it percent-decoded each
    /// segment and re-encoded only what the serializer escapes, so a%2Db read a-b and a%2Fb two segments.
    private static func normalizePath(_ raw: String, decoding: Bool = false) -> String {
        guard !raw.isEmpty else { return "/" }
        let parts = raw.split(separator: "/", omittingEmptySubsequences: false).map(String.init)
        var out: [String] = []
        for (i, part) in parts.enumerated() {
            if i == 0, part.isEmpty { continue }
            if decoding {
                let decoded = percentDecode(part)
                if decoded == "." { continue }
                if decoded == ".." {
                    if !out.isEmpty { out.removeLast() }
                    continue
                }
                out.append(pathEncode(decoded))
                continue
            }
            // WHATWG keeps the escapes a page used (a%2Db stays a%2Db, a%2Fb stays one
            // segment); only "." and ".." in any spelling are dot segments.
            let dots = part.lowercased().replacingOccurrences(of: "%2e", with: ".")
            if dots == "." { continue }
            if dots == ".." {
                if !out.isEmpty { out.removeLast() }
                continue
            }
            out.append(pathEncode(part))
        }
        var path = "/" + out.joined(separator: "/")
        while path.contains("//") { path = path.replacingOccurrences(of: "//", with: "/") }
        if path.count > 1, path.hasSuffix("/") { path.removeLast() }
        return path.isEmpty ? "/" : path
    }

    /// `application/x-www-form-urlencoded`, first value wins, the way `URLSearchParams.get` does.
    private static func formMap(_ query: String) -> [String: String] {
        var out: [String: String] = [:]
        guard !query.isEmpty else { return out }
        for pair in query.split(separator: "&", omittingEmptySubsequences: false) {
            let text = String(pair)
            guard !text.isEmpty else { continue }
            let name: String
            let value: String
            if let eq = text.firstIndex(of: "=") {
                name = formDecode(String(text[..<eq]))
                value = formDecode(String(text[text.index(after: eq)...]))
            } else {
                name = formDecode(text)
                value = ""
            }
            if out[name] == nil { out[name] = value }
        }
        return out
    }

    private static func formDecode(_ s: String) -> String {
        percentDecode(s.replacingOccurrences(of: "+", with: " "))
    }

    private static func percentDecode(_ s: String) -> String {
        var bytes: [UInt8] = []
        let chars = Array(s)
        var i = 0
        while i < chars.count {
            if chars[i] == "%", i + 2 < chars.count,
               let hi = chars[i + 1].hexDigitValue, let lo = chars[i + 2].hexDigitValue {
                bytes.append(UInt8((hi << 4) | lo))
                i += 3
                continue
            }
            bytes.append(contentsOf: String(chars[i]).utf8)
            i += 1
        }
        return String(decoding: bytes, as: UTF8.self)
    }

    /// Bytes the URL path serializer leaves as themselves. Everything else is `%HH`.
    private static func pathEncode(_ s: String) -> String {
        var out = ""
        for byte in s.utf8 {
            if pathByte(byte) {
                out.append(Character(UnicodeScalar(byte)))
            } else {
                out.append(String(format: "%%%02X", byte))
            }
        }
        return out
    }

    private static func pathByte(_ b: UInt8) -> Bool {
        if b <= 0x1f || b >= 0x7f { return false }
        switch b {
        case 0x20, 0x22, 0x23, 0x3c, 0x3e, 0x3f, 0x60, 0x7b, 0x7d: return false
        default: return true
        }
    }

    private static func matches(_ s: String, _ pattern: String) -> Bool {
        s.range(of: pattern, options: .regularExpression) != nil
    }
}
