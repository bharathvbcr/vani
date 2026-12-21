import Foundation

// The Mac app's copy of extension/src/fillreportwire.ts: validate what the page's fill report and the background's
// stamp say, clean the page text in them, and write one line of fill-reports.jsonl (BankStore.logFillReport).
// Both copies are held to extension/test/vectors/fill-report.json. A report never holds a value: a row is the
// field's own page text, its kind and widget, and why it was left. Page text is untrusted data.
// validate returns nil for anything a builder does not send (an unknown key at any level, a value outside its
// set or bounds); one bad row refuses the whole report, never a silent skip.

public enum FillReports {
    static let maxRowsV1 = 80
    static let maxRows = 250
    /// The TypeScript side bounds v1 at 32 KiB and v2 at 64 KiB; the host allows this much slack.
    static let maxReportBytesV1 = 40 * 1024
    static let maxReportBytes = 80 * 1024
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
    static let rowReasonsV1: Set<String> = [
        "no_match", "no_option", "untouchable", "manual", "detached", "not_run", "no_resume", "resume_unavailable", "refused",
        "no_cover", "cover_unavailable", "too_long", "check",
        "empty_required", "invalid", "unattached_file", "manual_action", "challenge_gate",
        "rejected_value", "review_flag", "review_unused", "apply_failed", "corrected", "undone", "learned", "frame_no_answer",
    ]
    static let rowReasons: Set<String> = rowReasonsV1.union(["filled", "has_value"])
    static let roundStops: Set<String> = ["max_rounds", "budget", "quiet", "nothing_new"]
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
    static let submitGates: Set<String> = ["off", "audit", "controls", "readback", "cover", "unconfirmed", "pending", "challenge"]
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
    private static let attemptIdRE = pattern("^[A-Za-z0-9_-]{1,64}\\z")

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

    private static let rowKeysV1 = ["reason", "kind", "widget", "cls", "label", "name", "automationId", "autocomplete", "required", "options", "via", "band", "detail", "round", "ms"]
    private static let rowKeysV2 = rowKeysV1 + ["section", "entryIndex", "fieldIndex"]
    private static let reportKeysV1 = ["v", "trigger", "exit", "portal", "scan", "filled", "rowsDropped", "rows", "meaning", "ms", "calls", "slow", "error", "submit"]
    private static let reportKeysV2 = reportKeysV1 + ["attemptId", "roundsDetail", "frameTopology"]
    private static let submitKeys = ["outcome", "gate", "controls", "confirmVia", "confirmMs", "postClickMissed"]
    private static let roundDetailKeys = ["scanned", "untried", "filled", "mutated", "stop", "fillMs", "settleMs"]
    private static let frameTopologyKeys = ["frames", "crossOrigin", "shadowRoots"]

    private static func row(_ x: Any, v: Int) -> [String: Any]? {
        guard let r = record(x), onlyKeys(r, v == 2 ? rowKeysV2 : rowKeysV1),
              let reason = oneOf(v == 2 ? rowReasons : rowReasonsV1, r["reason"]), let widget = oneOf(widgets, r["widget"]),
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
        if r["via"] != nil { guard let val = oneOf(vias, r["via"]) else { return nil }; out["via"] = val }
        if r["band"] != nil { guard let val = oneOf(bands, r["band"]) else { return nil }; out["band"] = val }
        // A detail this reader does not know (a newer build's) costs the row its detail, not the row or the report.
        if r["detail"] != nil, let val = oneOf(details, r["detail"]) { out["detail"] = val }
        if r["round"] != nil { guard let val = int(r["round"], maxRounds), val != 0 else { return nil }; out["round"] = val }
        if r["ms"] != nil { guard let val = int(r["ms"], maxMs) else { return nil }; out["ms"] = val }
        if v == 2 {
            if r["section"] != nil {
                guard let sec = raw(r["section"]) else { return nil }
                let cleaned = clean(sec, max: maxIdent)
                if cls != "standard" && !cleaned.isEmpty { return nil }
                out["section"] = cleaned
            }
            if r["entryIndex"] != nil { guard let val = int(r["entryIndex"], maxCount) else { return nil }; out["entryIndex"] = val }
            if r["fieldIndex"] != nil { guard let val = int(r["fieldIndex"], maxCount) else { return nil }; out["fieldIndex"] = val }
        }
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

    private static func roundDetailBlock(_ x: Any) -> [[String: Any]]? {
        guard let list = x as? [Any], list.count <= maxRounds else { return nil }
        var out: [[String: Any]] = []
        for item in list {
            guard let r = record(item), onlyKeys(r, roundDetailKeys),
                  let scanned = int(r["scanned"], maxCount), let untried = int(r["untried"], maxCount),
                  let filled = int(r["filled"], maxCount), BankValidator.isBool(r["mutated"]),
                  let fillMs = int(r["fillMs"], maxMs), let settleMs = int(r["settleMs"], maxMs) else { return nil }
            var rd: [String: Any] = [
                "scanned": scanned, "untried": untried, "filled": filled,
                "mutated": BankValidator.isTrue(r["mutated"]), "fillMs": fillMs, "settleMs": settleMs,
            ]
            if r["stop"] != nil { guard let st = oneOf(roundStops, r["stop"]) else { return nil }; rd["stop"] = st }
            out.append(rd)
        }
        return out
    }

    private static func frameTopologyBlock(_ x: Any) -> [String: Any]? {
        guard let f = record(x), onlyKeys(f, frameTopologyKeys),
              let frames = int(f["frames"], maxCount), let crossOrigin = int(f["crossOrigin"], maxCount),
              let shadowRoots = int(f["shadowRoots"], maxCount) else { return nil }
        return ["frames": frames, "crossOrigin": crossOrigin, "shadowRoots": shadowRoots]
    }

    /// The report as kept (the JSON object the TypeScript validateFillReport returns), or nil.
    public static func validate(_ rawReport: Any?) -> [String: Any]? {
        guard let r = record(rawReport), !BankValidator.isBool(r["v"]),
              let v = int(r["v"], 2), v == 1 || v == 2,
              onlyKeys(r, v == 2 ? reportKeysV2 : reportKeysV1),
              JSONSerialization.isValidJSONObject(r),
              let bytes = try? JSONSerialization.data(withJSONObject: r),
              bytes.count <= (v == 2 ? maxReportBytes : maxReportBytesV1),
              let trigger = oneOf(triggers, r["trigger"]), let exit = oneOf(exits, r["exit"]),
              let portal = shaped(portalRE, r["portal"]),
              let filled = int(r["filled"], maxCount), let rowsDropped = int(r["rowsDropped"], maxCount),
              let s = record(r["scan"]), onlyKeys(s, ["fields", "capped", "nodesCapped", "unread"]),
              let fields = int(s["fields"], maxCount), let unread = int(s["unread"], maxCount),
              BankValidator.isBool(s["capped"]), BankValidator.isBool(s["nodesCapped"]),
              let rawRows = r["rows"] as? [Any], rawRows.count <= (v == 2 ? maxRows : maxRowsV1) else { return nil }
        var rows: [[String: Any]] = []
        for x in rawRows { guard let checked = row(x, v: v) else { return nil }; rows.append(checked) }
        var out: [String: Any] = [
            "v": v, "trigger": trigger, "exit": exit, "portal": portal,
            "scan": ["fields": fields, "capped": BankValidator.isTrue(s["capped"]),
                     "nodesCapped": BankValidator.isTrue(s["nodesCapped"]), "unread": unread] as [String: Any],
            "filled": filled, "rowsDropped": rowsDropped, "rows": rows,
        ]
        if r["meaning"] != nil {
            guard let m = record(r["meaning"]), onlyKeys(m, ["state", "omitted"]),
                  let state = oneOf(meaningStates, m["state"]), let omitted = int(m["omitted"], maxCount) else { return nil }
            out["meaning"] = ["state": state, "omitted": omitted] as [String: Any]
        }
        if let ms = r["ms"] { guard let checked = msBlock(ms) else { return nil }; out["ms"] = checked }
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
                if let str = x["reason"] as? String, str == "filled" { reason = str }
                else if let val = oneOf(v == 2 ? rowReasons : rowReasonsV1, x["reason"]) { reason = val }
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
        if v == 2 {
            if r["attemptId"] != nil {
                guard let aid = shaped(attemptIdRE, r["attemptId"]) else { return nil }
                out["attemptId"] = aid
            }
            if let rdRaw = r["roundsDetail"] {
                guard let rd = roundDetailBlock(rdRaw) else { return nil }
                out["roundsDetail"] = rd
            }
            if let ftRaw = r["frameTopology"] {
                guard let ft = frameTopologyBlock(ftRaw) else { return nil }
                out["frameTopology"] = ft
            }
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
}
