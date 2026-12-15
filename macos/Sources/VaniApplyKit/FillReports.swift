import Foundation

// The Mac app's copy of extension/src/fillreportwire.ts: validate what the page's fill report and the background's
// stamp say, clean the page text in them, and write one line of fill-reports.jsonl (BankStore.logFillReport).
// Both copies are held to extension/test/vectors/fill-report.json. A report never holds a value: a row is the
// field's own page text, its kind and widget, and why it was left. Page text is untrusted data.
// validate returns nil for anything a builder does not send (an unknown key at any level, a value outside its
// set or bounds); one bad row refuses the whole report, never a silent skip.

public enum FillReports {
    static let maxRows = 80
    /// The TypeScript side bounds the report at 32 KiB; the host allows this much slack.
    static let maxReportBytes = 40 * 1024
    static let maxRawChars = 8000
    static let maxLabel = 200
    static let maxIdent = 80
    static let maxMessage = 200
    static let maxFrames = 5
    static let maxSlow = 5
    static let maxRounds = 8
    static let maxCount = 100_000
    static let maxMs = 600_000
    static let maxBankChunks = 1000
    /// ms.similar: the meaning check's calls, timed by the extension's background (fillreportwire.ts SIMILAR_VIAS).
    static let maxSimilarCalls = 16
    static let similarVias: Set<String> = ["oneshot", "resident", "fallback", "cache", "untimed", "pending"]

    static let triggers: Set<String> = ["fill", "step", "submit", "review", "apply", "suggest", "correction", "undo", "frames", "capture"]
    static let exits: Set<String> = ["done", "no_bank", "busy", "threw", "no_fields", "timeout"]
    static let rowReasons: Set<String> = [
        "no_match", "no_option", "untouchable", "manual", "detached", "not_run", "no_resume", "resume_unavailable", "refused",
        "no_cover", "cover_unavailable", "too_long", "check",
        "empty_required", "invalid", "unattached_file", "manual_action",
        "rejected_value", "review_flag", "review_unused", "apply_failed", "corrected", "undone", "learned", "frame_no_answer",
    ]
    static let details: Set<String> = [
        "kept_not", "type_to_search", "not_run", "none_chosen", "no_pdf", "no_text", "page_refused",
        "no_option_matched", "only_categories", "prompt_slow", "prompt_stuck", "prompt_gone",
        "list_empty", "fill_error", "search_slow",
    ]
    static let widgets: Set<String> = ["native", "combobox", "aria-radio", "aria-checkbox", "contenteditable", "split-date", "split-phone", ""]
    static let classes: Set<String> = ["standard", "self_id", "secret"]
    static let bands: Set<String> = ["high", "mid", "low"]
    static let meaningStates: Set<String> = ["none", "ran", "down", "timeout"]
    static let vias: Set<String> = ["signature", "autocomplete", "label", "intent", "fuzzy"]
    static let submitOutcomes: Set<String> = ["confirmed", "blocked", "unconfirmed", "aborted", "error"]
    static let submitGates: Set<String> = ["off", "audit", "controls", "readback", "cover", "unconfirmed", "pending"]
    static let confirmVias: Set<String> = ["mutation", "poll", "url", "redirect", "none"]

    // MARK: cleaning

    private static func stripped(_ cp: UInt32) -> Bool {
        cp <= 0x1f || (cp >= 0x7f && cp <= 0x9f) || (cp >= 0x200b && cp <= 0x200f) || (cp >= 0x202a && cp <= 0x202e)
            || (cp >= 0x2060 && cp <= 0x2069) || cp == 0xfeff || (cp >= 0xd800 && cp <= 0xdfff)
    }

    private static func blank(_ cp: UInt32) -> Bool {
        cp == 0x20 || cp == 0xa0 || cp == 0x1680 || (cp >= 0x2000 && cp <= 0x200a) || cp == 0x2028 || cp == 0x2029
            || cp == 0x202f || cp == 0x205f || cp == 0x3000
    }

    // ASCII classes, as the TypeScript patterns have them.
    private static let email = try! NSRegularExpression(pattern: "[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\\.[A-Za-z]{2,}")
    private static let numberish = try! NSRegularExpression(pattern: "\\+?[0-9][0-9 ().-]{5,}[0-9]")

    /// Page text made safe to keep: control, zero-width and bidi characters and every kind of space become one space
    /// (runs collapse, ends trimmed), emails become "[email]", a run holding 7 or more digits becomes "[number]",
    /// and the result is clipped to `max` Unicode scalars with trailing spaces trimmed.
    static func clean(_ s: String, max: Int) -> String {
        var out = String.UnicodeScalarView()
        var gap = false
        for u in s.unicodeScalars {
            if stripped(u.value) || blank(u.value) { gap = true; continue }
            if gap && !out.isEmpty { out.append(" ") }
            gap = false
            out.append(u)
        }
        var text = String(out)
        let whole = { (t: String) in NSRange(location: 0, length: (t as NSString).length) }
        text = email.stringByReplacingMatches(in: text, range: whole(text), withTemplate: "[email]")
        let ns = text as NSString
        var scrubbed = ""
        var last = 0
        for m in numberish.matches(in: text, range: whole(text)) {
            let hit = ns.substring(with: m.range)
            scrubbed += ns.substring(with: NSRange(location: last, length: m.range.location - last))
            scrubbed += hit.unicodeScalars.filter { $0.value >= 0x30 && $0.value <= 0x39 }.count >= 7 ? "[number]" : hit
            last = m.range.location + m.range.length
        }
        scrubbed += ns.substring(from: last)
        var clipped = String.UnicodeScalarView()
        clipped.append(contentsOf: scrubbed.unicodeScalars.prefix(max))
        var result = String(clipped)
        while result.hasSuffix(" ") { result.removeLast() }
        return result
    }

    private static let ident = try! NSRegularExpression(pattern: "^[A-Za-z0-9_.:\\[\\]-]*\\z")

    /// A field attribute (name, automation id, autocomplete) cleaned, or "" when it holds anything an attribute id does not.
    static func cleanIdent(_ s: String) -> String {
        let c = clean(s, max: maxIdent)
        return fits(ident, c) ? c : ""
    }

    // MARK: checks

    private static func fits(_ re: NSRegularExpression, _ s: String) -> Bool {
        re.firstMatch(in: s, range: NSRange(location: 0, length: (s as NSString).length)) != nil
    }

    private static func pattern(_ p: String) -> NSRegularExpression { try! NSRegularExpression(pattern: p) }
    private static let kindRE = pattern("^[a-z-]{0,32}\\z")
    private static let portalRE = pattern("^[a-z0-9_-]{1,32}\\z")
    private static let frameRE = pattern("^[A-Za-z0-9_.-]{1,80}:[0-9]{1,7}:[0-9]{1,7}\\z")
    private static let errorNameRE = pattern("^[A-Za-z]{1,40}\\z")
    private static let hostRE = pattern("^[a-z0-9.-]{1,253}\\z")
    private static let versionRE = pattern("^[0-9]{1,5}(\\.[0-9]{1,5}){0,3}\\z")
    private static let buildRE = pattern("^[A-Za-z0-9._-]{0,40}\\z")
    private static let similarViaRE = pattern("^[a-z_]{1,24}\\z")

    private static func record(_ x: Any?) -> [String: Any]? { x as? [String: Any] }
    private static func onlyKeys(_ o: [String: Any], _ allowed: [String]) -> Bool { o.keys.allSatisfy(allowed.contains) }
    private static func int(_ x: Any?, _ max: Int) -> Int? {
        guard let n = BankValidator.strictInt(x), n >= 0, n <= max else { return nil }
        return n
    }
    private static func oneOf(_ set: Set<String>, _ x: Any?) -> String? {
        guard !BankValidator.isNumber(x), let s = x as? String, set.contains(s) else { return nil }
        return s
    }
    private static func shaped(_ re: NSRegularExpression, _ x: Any?) -> String? {
        guard let s = x as? String, fits(re, s) else { return nil }
        return s
    }
    /// A string as sent, in UTF-16 units like JavaScript's length: a longer one is refused, not clipped.
    private static func raw(_ x: Any?) -> String? {
        guard let s = x as? String, s.utf16.count <= maxRawChars else { return nil }
        return s
    }

    private static let rowKeys = ["reason", "kind", "widget", "cls", "label", "name", "automationId", "autocomplete", "required", "options", "via", "band", "detail", "round", "ms"]
    private static let reportKeys = ["v", "trigger", "exit", "portal", "scan", "filled", "rowsDropped", "rows", "meaning", "ms", "calls", "slow", "error", "submit"]
    private static let submitKeys = ["outcome", "gate", "controls", "confirmVia", "confirmMs", "postClickMissed"]

    private static func row(_ x: Any) -> [String: Any]? {
        guard let r = record(x), onlyKeys(r, rowKeys),
              let reason = oneOf(rowReasons, r["reason"]), let widget = oneOf(widgets, r["widget"]),
              let cls = oneOf(classes, r["cls"]), let kind = shaped(kindRE, r["kind"]),
              let label = raw(r["label"]), let name = raw(r["name"]), let automationId = raw(r["automationId"]),
              let autocomplete = raw(r["autocomplete"]), BankValidator.isBool(r["required"]),
              let options = int(r["options"], 10_000) else { return nil }
        var out: [String: Any] = [
            "reason": reason, "kind": kind, "widget": widget, "cls": cls,
            "label": clean(label, max: maxLabel), "name": cleanIdent(name), "automationId": cleanIdent(automationId),
            "autocomplete": cleanIdent(autocomplete), "required": BankValidator.isTrue(r["required"]), "options": options,
        ]
        // A withheld row stays withheld: a self-ID or secret field's text and attributes are never kept.
        if cls != "standard" && (out["label"] as? String != "" || out["name"] as? String != ""
            || out["automationId"] as? String != "" || out["autocomplete"] as? String != "") { return nil }
        if r["via"] != nil { guard let v = oneOf(vias, r["via"]) else { return nil }; out["via"] = v }
        if r["band"] != nil { guard let v = oneOf(bands, r["band"]) else { return nil }; out["band"] = v }
        // A detail this reader does not know (a newer build's) costs the row its detail, not the row or the report.
        if r["detail"] != nil, let v = oneOf(details, r["detail"]) { out["detail"] = v }
        if r["round"] != nil { guard let v = int(r["round"], maxRounds), v != 0 else { return nil }; out["round"] = v }
        if r["ms"] != nil { guard let v = int(r["ms"], maxMs) else { return nil }; out["ms"] = v }
        return out
    }

    private static func msBlock(_ x: Any) -> [String: Any]? {
        let counters = ["total", "firstWrite", "bank", "scan", "meaning", "contacts", "choose"]
        guard let m = record(x), onlyKeys(m, counters + ["rounds", "bankNative", "bankChunks", "similar"]), let rounds = m["rounds"] as? [Any],
              rounds.count <= maxRounds else { return nil }
        var out: [String: Any] = [:]
        for k in counters {
            guard let v = int(m[k], maxMs) else { return nil }
            out[k] = v
        }
        var kept: [[String: Any]] = []
        for item in rounds {
            guard let r = record(item), onlyKeys(r, ["fill", "settle"]),
                  let fill = int(r["fill"], maxMs), let settle = int(r["settle"], maxMs) else { return nil }
            kept.append(["fill": fill, "settle": settle])
        }
        out["rounds"] = kept
        // The two bank-read fields come together: native time without a chunk count (or the reverse) is not a timed read.
        if m["bankNative"] != nil || m["bankChunks"] != nil {
            guard let native = int(m["bankNative"], maxMs), let chunks = int(m["bankChunks"], maxBankChunks), chunks != 0 else { return nil }
            out["bankNative"] = native
            out["bankChunks"] = chunks
        }
        if let raw = m["similar"] {
            guard let list = raw as? [Any], !list.isEmpty, list.count <= maxSimilarCalls else { return nil }
            var calls: [[String: Any]] = []
            for item in list { guard let c = similarCall(item) else { return nil }; calls.append(c) }
            out["similar"] = calls
        }
        return out
    }

    /// One ms.similar entry as kept, or nil (fillreportwire.ts similarCall): a native time only where the Mac app timed the
    /// call, warm only for the resident process, and an unknown via of the right shape kept as untimed (wall only).
    private static func similarCall(_ x: Any) -> [String: Any]? {
        guard let c = record(x), onlyKeys(c, ["via", "wall", "native", "warm"]), let via = c["via"] as? String,
              fits(similarViaRE, via), let wall = int(c["wall"], maxMs) else { return nil }
        guard similarVias.contains(via) else { return ["via": "untimed", "wall": wall] }
        guard ["oneshot", "resident", "fallback"].contains(via) else {
            return c["native"] == nil && c["warm"] == nil ? ["via": via, "wall": wall] : nil
        }
        guard let native = int(c["native"], maxMs) else { return nil }
        guard via == "resident" else { return c["warm"] == nil ? ["via": via, "wall": wall, "native": native] : nil }
        guard BankValidator.isBool(c["warm"]) else { return nil }
        return ["via": via, "wall": wall, "native": native, "warm": BankValidator.isTrue(c["warm"])]
    }

    private static func submitBlock(_ x: Any) -> [String: Any]? {
        guard let s = record(x), onlyKeys(s, submitKeys),
              let outcome = oneOf(submitOutcomes, s["outcome"]) else { return nil }
        var out: [String: Any] = ["outcome": outcome]
        if s["gate"] != nil { guard let v = oneOf(submitGates, s["gate"]) else { return nil }; out["gate"] = v }
        if s["controls"] != nil { guard let v = int(s["controls"], maxCount) else { return nil }; out["controls"] = v }
        if s["confirmVia"] != nil { guard let v = oneOf(confirmVias, s["confirmVia"]) else { return nil }; out["confirmVia"] = v }
        if s["confirmMs"] != nil { guard let v = int(s["confirmMs"], maxMs) else { return nil }; out["confirmMs"] = v }
        if s["postClickMissed"] != nil { guard let v = int(s["postClickMissed"], maxCount) else { return nil }; out["postClickMissed"] = v }
        return out
    }

    /// The report as kept (the JSON object the TypeScript validateFillReport returns), or nil.
    public static func validate(_ rawReport: Any?) -> [String: Any]? {
        guard let r = record(rawReport), onlyKeys(r, reportKeys), int(r["v"], 1) == 1, !BankValidator.isBool(r["v"]),
              JSONSerialization.isValidJSONObject(r),
              let bytes = try? JSONSerialization.data(withJSONObject: r), bytes.count <= maxReportBytes,
              let trigger = oneOf(triggers, r["trigger"]), let exit = oneOf(exits, r["exit"]),
              let portal = shaped(portalRE, r["portal"]),
              let filled = int(r["filled"], maxCount), let rowsDropped = int(r["rowsDropped"], maxCount),
              let s = record(r["scan"]), onlyKeys(s, ["fields", "capped", "nodesCapped", "unread"]),
              let fields = int(s["fields"], maxCount), let unread = int(s["unread"], maxCount),
              BankValidator.isBool(s["capped"]), BankValidator.isBool(s["nodesCapped"]),
              let rawRows = r["rows"] as? [Any], rawRows.count <= maxRows else { return nil }
        var rows: [[String: Any]] = []
        for x in rawRows { guard let v = row(x) else { return nil }; rows.append(v) }
        var out: [String: Any] = [
            "v": 1, "trigger": trigger, "exit": exit, "portal": portal,
            "scan": ["fields": fields, "capped": BankValidator.isTrue(s["capped"]),
                     "nodesCapped": BankValidator.isTrue(s["nodesCapped"]), "unread": unread] as [String: Any],
            "filled": filled, "rowsDropped": rowsDropped, "rows": rows,
        ]
        if r["meaning"] != nil {
            guard let m = record(r["meaning"]), onlyKeys(m, ["state", "omitted"]),
                  let state = oneOf(meaningStates, m["state"]), let omitted = int(m["omitted"], maxCount) else { return nil }
            out["meaning"] = ["state": state, "omitted": omitted] as [String: Any]
        }
        if let ms = r["ms"] { guard let v = msBlock(ms) else { return nil }; out["ms"] = v }
        if r["calls"] != nil {
            guard let c = record(r["calls"]), onlyKeys(c, ["contacts", "choose", "similar"]),
                  let contacts = int(c["contacts"], maxCount), let choose = int(c["choose"], maxCount),
                  let similar = int(c["similar"], maxCount) else { return nil }
            out["calls"] = ["contacts": contacts, "choose": choose, "similar": similar]
        }
        if let slowRaw = r["slow"] {
            guard let list = slowRaw as? [Any], list.count <= maxSlow else { return nil }
            var slow: [[String: Any]] = []
            for item in list {
                guard let x = record(item), onlyKeys(x, ["widget", "kind", "ms", "reason"]),
                      let widget = oneOf(widgets, x["widget"]), let ms = int(x["ms"], maxMs), let kind = shaped(kindRE, x["kind"]) else { return nil }
                let reason: String
                if let s = x["reason"] as? String, s == "filled" { reason = s }
                else if let v = oneOf(rowReasons, x["reason"]) { reason = v }
                else { return nil }
                slow.append(["widget": widget, "kind": kind, "ms": ms, "reason": reason])
            }
            out["slow"] = slow
        }
        if let errRaw = r["error"] {
            guard let e = record(errRaw), onlyKeys(e, ["name", "message", "at"]), let at = e["at"] as? [Any], at.count <= 10,
                  let message = raw(e["message"]) else { return nil }
            var frames: [String] = []
            for a in at {
                guard let s = raw(a) else { return nil }
                if fits(frameRE, s) { frames.append(s) }
            }
            out["error"] = ["name": shaped(errorNameRE, e["name"]) ?? "Error", "message": clean(message, max: maxMessage),
                            "at": Array(frames.prefix(maxFrames))] as [String: Any]
        }
        if let subRaw = r["submit"] {
            guard let s = submitBlock(subRaw) else { return nil }
            out["submit"] = s
        }
        return out
    }

    /// The background's stamp as kept, or nil: hostnames lower-cased and of hostname characters only, a dotted
    /// version, a short build id.
    public static func validateMeta(_ rawMeta: Any?) -> [String: Any]? {
        guard let m = record(rawMeta), onlyKeys(m, ["host", "topHost", "version", "build", "dropped"]),
              let hostRaw = m["host"] as? String, let topRaw = m["topHost"] as? String,
              let host = shaped(hostRE, hostRaw.lowercased()), let topHost = shaped(hostRE, topRaw.lowercased()),
              let version = shaped(versionRE, m["version"]), let build = shaped(buildRE, m["build"]),
              let dropped = int(m["dropped"], 1_000_000) else { return nil }
        return ["host": host, "topHost": topHost, "version": version, "build": build, "dropped": dropped]
    }

    /// One fill-reports.jsonl line (newline-ended, keys sorted) for a validated report and meta.
    static func line(report: [String: Any], meta: [String: Any], source: Source, now: Date) throws -> Data {
        var o: [String: Any] = ["at": isoNow(now), "report": report, "source": source.rawValue]
        for k in ["host", "topHost", "version", "build", "dropped"] { o[k] = meta[k] }
        guard JSONSerialization.isValidJSONObject(o) else { throw BankError("fill report is not JSON") }
        var data = try JSONSerialization.data(withJSONObject: o, options: [.sortedKeys, .withoutEscapingSlashes])
        data.append(0x0A)
        return data
    }

    // MARK: personal-data scrubbing

    private static let maxIdent = 2000
    private static let maxIdentChars = 200
    private static let minIdentChars = 3
    private static let identOverflow = "\u{0000}overflow"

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
    private static let genericURLSegments: Set<String> = ["in", "pub", "profile", "www", "users", "user", "about", "home"]

    private static let combiningMarksRE = pattern("\\p{M}+")
    private static let nonWordRE = pattern("[^\\p{L}\\p{N}]+")
    private static let camelBreakRE = pattern("([\\p{Ll}\\p{Nd}])(\\p{Lu})")
    private static let lettersWordRE = pattern("^\\p{L}{3,}\\z")
    private static let asidesRE = pattern("\\([^)]*\\)|\\[[^\\]]*\\]")
    private static let urlShapeRE = pattern("(?i)(?:https?://|www\\.)\\S+")
    private static let contactDetailRE = pattern(
        "^(?:(?:your|my|primary|secondary|personal|home|current|mailing|permanent|residential|billing|work|business|preferred|legal|contact|alternate|main|what|is|the|please|enter|provide|a|an|optional|required) )*(?:e ?mail|emails|contact number|(?:phone|telephone|tel|mobile|cell|cellphone|fax)|(?:street )?address|street|(?:zip|postal)(?: (?:or )?(?:zip|postal))?(?: ?code)?|(?:post|pin) ?code|linked ?in|git ?hub|git ?lab|twitter|instagram|facebook|mastodon|bluesky|skype|telegram|whatsapp|discord|handle|contact (?:info|information|details?)|web ?site|personal site|homepage|home page|portfolio|url|link|links)(?: (?:optional|required|number|no|phone|handle|address|url|link|profile|page|account|national|line ?[0-9]|[0-9]))*\\z"
    )

    private static func replace(_ re: NSRegularExpression, in s: String, with template: String) -> String {
        re.stringByReplacingMatches(in: s, range: NSRange(location: 0, length: (s as NSString).length), withTemplate: template)
    }

    private static func camelWords(_ s: String) -> String {
        replace(camelBreakRE, in: s, with: "$1 $2")
    }

    private static func words(_ s: String) -> String {
        let folded = replace(combiningMarksRE, in: s.decomposedStringWithCompatibilityMapping, with: "").lowercased()
        return replace(nonWordRE, in: folded, with: " ").trimmingCharacters(in: .whitespaces)
    }

    private static func wordsOf(_ s: String) -> [String] {
        words(s).split(separator: " ").map(String.init)
    }

    private static func ownNameWording(_ w: String) -> Bool {
        let ps = wordsOf(w)
        if ps.contains(where: { otherParty.contains($0) }) { return false }
        if ps.count == 1 && ps[0] == "name" { return true }
        if ps.contains(where: { ownNameWords.contains($0) }) { return true }
        return ps.contains(where: { $0 == "name" || $0 == "names" }) && ps.contains(where: { ownNameQualifiers.contains($0) })
    }

    private static func identifyingWording(_ w: String) -> Bool {
        let ps = wordsOf(w)
        if ps.contains(where: { nameWords.contains($0) || ownNameWords.contains($0) }) {
            return ownNameWording(w)
        }
        return fits(contactDetailRE, words(replace(asidesRE, in: w, with: " ")))
    }

    private static func contactShaped(_ s: String) -> Bool {
        if fits(email, s) || fits(urlShapeRE, s) { return true }
        let ns = s as NSString
        for m in numberish.matches(in: s, range: NSRange(location: 0, length: ns.length)) {
            let hit = ns.substring(with: m.range)
            if hit.unicodeScalars.filter({ $0.value >= 0x30 && $0.value <= 0x39 }).count >= 7 { return true }
        }
        return false
    }

    private static func identifyingAnswer(_ a: Answer) -> Bool {
        if contactKinds.contains(a.kind) || a.value.contains(where: contactShaped) { return true }
        return ([a.key] + a.labels).contains(where: identifyingWording)
    }

    /// Identifying words extracted from the saved answer bank and the full Jarvis contact catalog
    /// (including `city` and `country`), longest first. Returns `[identOverflow]` on bound overflow
    /// so scrubbing fails closed.
    public static func identifyingWords(bank: Bank?, jarvisContacts: [String: String]) -> [String] {
        var out = Set<String>()
        var overflow = false

        func add(_ s: String) {
            var w = words(s)
            if w.count > maxIdentChars {
                let prefix = String(w.prefix(maxIdentChars))
                guard let space = prefix.lastIndex(of: " ") else { overflow = true; return }
                let clipped = String(prefix[..<space])
                if clipped.count < minIdentChars { overflow = true; return }
                w = clipped
            }
            if w.count < minIdentChars || out.contains(w) { return }
            if out.count >= maxIdent { overflow = true; return }
            out.insert(w)
        }

        if let bank {
            for a in bank.answers.values {
                guard identifyingAnswer(a) else { continue }
                let named = ([a.key] + a.labels).contains(where: ownNameWording)
                for v in a.value {
                    add(v)
                    if named && v.count <= 60 {
                        for p in wordsOf(v) where fits(lettersWordRE, p) { add(p) }
                    }
                }
            }
        }

        for jarvisKey in jarvisContacts.keys.sorted() {
            guard let raw = jarvisContacts[jarvisKey] else { continue }
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty else { continue }
            add(trimmed)
            if jarvisKey == "given_name" || jarvisKey == "family_name" || ownNameWording(jarvisKey) {
                if trimmed.count <= 60 {
                    for p in wordsOf(trimmed) where fits(lettersWordRE, p) { add(p) }
                }
            }
            if jarvisKey == "github" || jarvisKey == "linkedin" || jarvisKey == "website" {
                let stripped = trimmed.split(separator: "?", maxSplits: 1).first.map(String.init) ?? trimmed
                let noFrag = stripped.split(separator: "#", maxSplits: 1).first.map(String.init) ?? stripped
                if let last = noFrag.split(separator: "/").last.map(String.init),
                   last.count >= minIdentChars,
                   !genericURLSegments.contains(last.lowercased()) {
                    add(last)
                }
            }
        }

        if overflow { return [identOverflow] }
        return out.sorted { $0.count == $1.count ? $0 < $1 : $0.count > $1.count }
    }

    static func holdsIdentifying(_ text: String, idents: [String]) -> Bool {
        guard !idents.isEmpty else { return false }
        if idents.count == 1 && idents[0] == identOverflow {
            return !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
        let hay = " \(words(text)) "
        return idents.contains { hay.contains(" \($0) ") }
    }

    private static func scrubText(_ text: String, idents: [String], max: Int) -> String {
        guard !text.isEmpty, holdsIdentifying(text, idents: idents) else { return text }
        if idents.count == 1 && idents[0] == identOverflow { return "" }
        var out = text
        for ident in idents {
            guard holdsIdentifying(out, idents: [ident]) else { continue }
            let tokens = ident.split(separator: " ").map { NSRegularExpression.escapedPattern(for: String($0)) }
            guard !tokens.isEmpty else { continue }
            let expr = "(?<![\\p{L}\\p{N}])" + tokens.joined(separator: "[^\\p{L}\\p{N}]+") + "(?![\\p{L}\\p{N}])"
            if let re = try? NSRegularExpression(pattern: expr, options: [.caseInsensitive]) {
                out = replace(re, in: out, with: "[you]")
            }
        }
        // Fail closed if NFKD/accent folding still matches an identifying word after literal replacement.
        if holdsIdentifying(out, idents: idents) { return "" }
        return clean(out, max: max)
    }

    /// Scrubs a validated fill report's row labels, field attributes, and error message against
    /// `identifyingWords` before persistence to `fill-reports.jsonl`.
    public static func scrub(_ report: [String: Any], identifyingWords idents: [String]) -> [String: Any] {
        guard !idents.isEmpty else { return report }
        var out = report
        if let rawRows = report["rows"] as? [[String: Any]] {
            out["rows"] = rawRows.map { row -> [String: Any] in
                var r = row
                if let label = row["label"] as? String {
                    r["label"] = scrubText(label, idents: idents, max: maxLabel)
                }
                for attr in ["name", "automationId", "autocomplete"] {
                    if let val = row[attr] as? String, !val.isEmpty,
                       holdsIdentifying(val, idents: idents) || holdsIdentifying(camelWords(val), idents: idents) {
                        r[attr] = ""
                    }
                }
                return r
            }
        }
        if var err = report["error"] as? [String: Any], let message = err["message"] as? String {
            err["message"] = scrubText(message, idents: idents, max: maxMessage)
            out["error"] = err
        }
        return out
    }
}

/// Short-lived in-memory cache of Jarvis contacts for host-side fill-report scrubbing.
/// Never persists contacts to disk; invalidates on `contacts` `put`/`import`, TTL expiry,
/// or changes to `jarvis.json`, `contacts-copied`, or `VANI_JARVIS_*`.
public final class FillReportContactsCache: @unchecked Sendable {
    public static let shared = FillReportContactsCache()
    public static let defaultTTL: TimeInterval = 30

    public enum LoadResult: Equatable, Sendable {
        case absent
        case loaded([String: String])
        case failed(String)
    }

    private struct ConfigSignature: Equatable {
        let location: JarvisLocation
        let modTime: TimeInterval?
        let fileSize: UInt64?
        let fileInode: UInt64?
        let markerExists: Bool

        static func current(directory: URL, location: JarvisLocation) -> ConfigSignature {
            let file = directory.appendingPathComponent(JarvisLocation.fileName)
            let attrs = try? FileManager.default.attributesOfItem(atPath: file.path)
            let mod = (attrs?[.modificationDate] as? Date)?.timeIntervalSince1970
            let size = (attrs?[.size] as? NSNumber)?.uint64Value
            let inode = (attrs?[.systemFileNumber] as? NSNumber)?.uint64Value
            return ConfigSignature(
                location: location,
                modTime: mod,
                fileSize: size,
                fileInode: inode,
                markerExists: ContactsMarker.exists(in: directory)
            )
        }
    }

    private struct Entry {
        let signature: ConfigSignature
        let fetchedAt: Date
        let contacts: [String: String]
    }

    private let lock = NSLock()
    private let ttl: TimeInterval
    private var entries: [String: Entry] = [:]
    private var generations: [String: UInt64] = [:]
    private var globalGen: UInt64 = 0

    public init(ttl: TimeInterval = FillReportContactsCache.defaultTTL) {
        self.ttl = ttl
    }

    private static func dirKey(_ directory: URL) -> String {
        directory.standardizedFileURL.path
    }

    public func invalidate(for storeDirectory: URL) {
        let key = Self.dirKey(storeDirectory)
        lock.withLock {
            generations[key, default: 0] &+= 1
            entries.removeValue(forKey: key)
        }
    }

    public func clear() {
        lock.withLock {
            globalGen &+= 1
            entries.removeAll()
            generations.removeAll()
        }
    }

    public func load(
        storeDirectory: URL,
        contacts: ContactsRunning?,
        environment: [String: String] = ProcessInfo.processInfo.environment,
        now: Date = Date()
    ) -> LoadResult {
        let key = Self.dirKey(storeDirectory)
        switch JarvisLocation.load(from: storeDirectory, environment: environment) {
        case .absent:
            lock.withLock { entries.removeValue(forKey: key) }
            return .absent
        case let .broken(reason):
            lock.withLock { entries.removeValue(forKey: key) }
            return .failed(reason)
        case let .configured(location):
            let sig = ConfigSignature.current(directory: storeDirectory, location: location)
            let (cached, dirGen, gGen): ([String: String]?, UInt64, UInt64) = lock.withLock {
                if let entry = entries[key],
                   entry.signature == sig,
                   now.timeIntervalSince(entry.fetchedAt) < ttl {
                    return (entry.contacts, generations[key, default: 0], globalGen)
                }
                return (nil, generations[key, default: 0], globalGen)
            }
            if let cached { return .loaded(cached) }
            guard let contacts else { return .failed("contacts backend is unavailable") }
            var values: [String: String] = [:]
            for catalogKey in Bank.jarvisKeyByAnswerKey.values.sorted() {
                let reply = contacts.run(["op": "get", "key": catalogKey])
                if let text = reply["text"] as? String,
                   !text.isEmpty,
                   reply["error"] == nil,
                   reply["code"] == nil,
                   (reply["status"] as? String) != "not_run" {
                    values[catalogKey] = text
                    continue
                }
                if Bank.contactNeverStored(reply) {
                    continue
                }
                let reason = (reply["error"] as? String)
                    ?? (reply["note"] as? String)
                    ?? "jarvis contact lookup failed"
                return .failed(reason)
            }
            lock.withLock {
                if globalGen == gGen && generations[key, default: 0] == dirGen {
                    entries[key] = Entry(signature: sig, fetchedAt: now, contacts: values)
                }
            }
            return .loaded(values)
        }
    }
}
