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
    private static let reportKeys = ["v", "trigger", "exit", "portal", "scan", "filled", "rowsDropped", "rows", "meaning", "ms", "calls", "slow", "error"]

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
        // A withheld label stays withheld: a self-ID or secret field's question is never kept.
        if cls != "standard" && out["label"] as? String != "" { return nil }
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

    // MARK: Jarvis PII scrubbing

    /// Bounds all Jarvis contact reads (`list` + `get`s) for one fill report, matching Go's `autofillJarvisTimeout`.
    public static let jarvisScrubTimeout: TimeInterval = 15

    private static let minJarvisScrubScalars = 3
    private static let maxJarvisScrubScalars = 300
    private static let redactedMask = "[redacted]"

    /// Deterministic, deduplicated owner scrubbing strings extracted from a Jarvis key->value map, sorted longest-first:
    /// combined `given_name` + `family_name`, every non-empty stored value (including `city` and `country`),
    /// scheme/`www.`-stripped URL forms, and alphanumeric name tokens of at least 3 Unicode scalars.
    static func jarvisScrubStrings(from values: [String: String]) -> [String] {
        guard !values.isEmpty else { return [] }
        var seen: Set<String> = []
        var out: [String] = []
        func add(_ raw: String) {
            let s = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            let count = s.unicodeScalars.count
            guard count >= minJarvisScrubScalars, count <= maxJarvisScrubScalars else { return }
            let key = s.lowercased()
            guard seen.insert(key).inserted else { return }
            out.append(s)
        }

        let given = (values["given_name"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        let family = (values["family_name"] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        if !given.isEmpty && !family.isEmpty {
            add("\(given) \(family)")
        }

        for k in values.keys.sorted() {
            let v = (values[k] ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
            if v.isEmpty { continue }
            add(v)
            let stripped = stripURLPrefix(v)
            if !stripped.isEmpty && stripped != v {
                add(stripped)
            }
            if k.lowercased().contains("name") {
                var token = String.UnicodeScalarView()
                for u in v.unicodeScalars {
                    if CharacterSet.letters.contains(u) || CharacterSet.decimalDigits.contains(u) {
                        token.append(u)
                    } else if !token.isEmpty {
                        add(String(token))
                        token.removeAll(keepingCapacity: true)
                    }
                }
                if !token.isEmpty { add(String(token)) }
            }
        }

        return out.sorted { lhs, rhs in
            let lc = lhs.unicodeScalars.count, rc = rhs.unicodeScalars.count
            if lc != rc { return lc > rc }
            return lhs < rhs
        }
    }

    private static func stripURLPrefix(_ s: String) -> String {
        let lower = s.lowercased()
        var scalars: String.UnicodeScalarView.SubSequence
        if lower.hasPrefix("https://") {
            scalars = s.unicodeScalars.dropFirst(8)
        } else if lower.hasPrefix("http://") {
            scalars = s.unicodeScalars.dropFirst(7)
        } else {
            return ""
        }
        if String(scalars).lowercased().hasPrefix("www.") {
            scalars = scalars.dropFirst(4)
        }
        while scalars.last == "/" {
            scalars = scalars.dropLast()
        }
        return String(scalars)
    }

    private static func isASCIILetter(_ u: unichar) -> Bool {
        (u >= 0x41 && u <= 0x5A) || (u >= 0x61 && u <= 0x7A)
    }

    /// Replaces case-insensitive occurrences of any string in `ownerStrings` with `[redacted]`, skipping a match only when
    /// an ASCII letter touches an ASCII letter at its edge (matching Go's `llmbackend.Scrubber`), then clips to `max` scalars.
    static func scrub(_ text: String, ownerStrings: [String], max: Int) -> String {
        guard !text.isEmpty, !ownerStrings.isEmpty else { return text }
        var current = text
        for needle in ownerStrings {
            guard !needle.isEmpty,
                  let re = try? NSRegularExpression(pattern: NSRegularExpression.escapedPattern(for: needle), options: [.caseInsensitive]) else {
                continue
            }
            let ns = current as NSString
            let matches = re.matches(in: current, range: NSRange(location: 0, length: ns.length))
            guard !matches.isEmpty else { continue }
            var rebuilt = ""
            var last = 0
            var changed = false
            for m in matches {
                let start = m.range.location
                let length = m.range.length
                let end = start + length
                guard length > 0, start >= last else { continue }
                let firstChar = ns.character(at: start)
                let lastChar = ns.character(at: end - 1)
                if isASCIILetter(firstChar), start > 0, isASCIILetter(ns.character(at: start - 1)) { continue }
                if isASCIILetter(lastChar), end < ns.length, isASCIILetter(ns.character(at: end)) { continue }
                rebuilt += ns.substring(with: NSRange(location: last, length: start - last))
                rebuilt += redactedMask
                last = end
                changed = true
            }
            if changed {
                rebuilt += ns.substring(from: last)
                current = rebuilt
            }
        }
        var clipped = String.UnicodeScalarView()
        clipped.append(contentsOf: current.unicodeScalars.prefix(max))
        var result = String(clipped)
        while result.hasSuffix(" ") { result.removeLast() }
        return result
    }

    /// Redacts every string in `ownerStrings` from a validated fill report's row labels (and matching identifier attributes)
    /// and error message before disk persistence.
    public static func scrubbing(_ report: [String: Any], with ownerStrings: [String]) -> [String: Any] {
        guard !ownerStrings.isEmpty else { return report }
        var out = report
        if var rows = out["rows"] as? [[String: Any]] {
            for i in rows.indices {
                if let label = rows[i]["label"] as? String, !label.isEmpty {
                    rows[i]["label"] = scrub(label, ownerStrings: ownerStrings, max: maxLabel)
                }
                if let name = rows[i]["name"] as? String, !name.isEmpty,
                   scrub(name, ownerStrings: ownerStrings, max: maxIdent) != name {
                    rows[i]["name"] = ""
                }
                if let automationId = rows[i]["automationId"] as? String, !automationId.isEmpty,
                   scrub(automationId, ownerStrings: ownerStrings, max: maxIdent) != automationId {
                    rows[i]["automationId"] = ""
                }
            }
            out["rows"] = rows
        }
        if var err = out["error"] as? [String: Any], let message = err["message"] as? String, !message.isEmpty {
            err["message"] = scrub(message, ownerStrings: ownerStrings, max: maxMessage)
            out["error"] = err
        }
        return out
    }

    /// Loads stored Jarvis contact values for host-side fill-report scrubbing.
    /// Returns `.success([])` when Jarvis is not configured. Fails closed (`.failure`) when Jarvis is configured
    /// (via `VANI_JARVIS_*`, `jarvis.json`, `contacts-copied`, or an active `contacts` backend) and cannot be read
    /// or exceeds `timeout`. Contact values are never logged or included in errors.
    static func loadJarvisScrubStrings(storeDirectory: URL, contacts: ContactsRunning?,
                                       environment: [String: String] = ProcessInfo.processInfo.environment,
                                       timeout: TimeInterval = jarvisScrubTimeout,
                                       now: () -> Date = Date.init) -> Result<[String], BankError> {
        let envConfigured = !(environment["VANI_JARVIS_BINARY"] ?? "").isEmpty
            || !(environment["VANI_JARVIS_ROOT"] ?? "").isEmpty
            || !(environment["VANI_JARVIS_BANK"] ?? "").isEmpty
        let filePresent = FileManager.default.fileExists(atPath: storeDirectory.appendingPathComponent(JarvisLocation.fileName).path)
        let markerPresent = ContactsMarker.exists(in: storeDirectory)
        let configured = envConfigured || filePresent || markerPresent

        guard let contacts else {
            return configured ? .failure(BankError("jarvis contacts unavailable")) : .success([])
        }

        let deadline = now().addingTimeInterval(timeout)
        let listReply = contacts.run(["op": "list"])
        if now() >= deadline {
            return .failure(BankError("jarvis contacts timed out"))
        }
        if listReply["code"] as? String == "unsupported" {
            return configured ? .failure(BankError("jarvis contacts unavailable")) : .success([])
        }
        guard listReply["error"] == nil,
              listReply["status"] as? String != "not_run",
              let keys = listReply["keys"] as? [String] else {
            return .failure(BankError("jarvis contacts unavailable"))
        }

        var values: [String: String] = [:]
        var seen: Set<String> = []
        for key in keys {
            guard seen.insert(key).inserted else { continue }
            if now() >= deadline {
                return .failure(BankError("jarvis contacts timed out"))
            }
            let getReply = contacts.run(["op": "get", "key": key])
            if now() >= deadline {
                return .failure(BankError("jarvis contacts timed out"))
            }
            if let text = getReply["text"] as? String,
               getReply["error"] == nil,
               getReply["status"] as? String != "not_run" {
                values[key] = text
                continue
            }
            if getReply["code"] as? String == "E_JARVIS",
               (getReply["error"] as? String)?.contains("not stored") == true {
                continue
            }
            return .failure(BankError("jarvis contacts unavailable"))
        }
        return .success(jarvisScrubStrings(from: values))
    }
}
