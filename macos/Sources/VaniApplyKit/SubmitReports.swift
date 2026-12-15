import Foundation

// The Mac app's copy of extension/src/submitreportwire.ts: validate programmatic submission
// lifecycle reports (gate, click, confirm, redirect, abort) and write one line of
// submit-reports.jsonl (BankStore.logSubmitReport). Both copies are held to
// extension/test/vectors/submit-report.json. Text cleaning and meta validation reuse
// FillReports.swift so both logs enforce identical scrubbing rules.

public enum SubmitReports {
    static let maxAuditRows = 20
    static let maxControlLabels = 10
    static let maxControlLabel = 80
    /// The TypeScript side bounds the report at 16 KiB; the host allows this much slack.
    static let maxReportBytes = 20 * 1024

    static let stages: Set<String> = ["gate", "click", "confirm", "redirect", "abort"]
    static let outcomes: Set<String> = ["blocked", "clicked", "confirmed", "unconfirmed", "timeout", "aborted", "pending", "error"]
    static let gates: Set<String> = ["off", "unconfirmed", "audit", "controls", "readback", "cover", "pending", "bad_request"]
    static let confirmVias: Set<String> = ["mutation", "url", "poll", "dom", "none"]

    private static func fits(_ re: NSRegularExpression, _ s: String) -> Bool {
        re.firstMatch(in: s, range: NSRange(location: 0, length: (s as NSString).length)) != nil
    }

    private static func pattern(_ p: String) -> NSRegularExpression { try! NSRegularExpression(pattern: p) }
    private static let portalRE = pattern("^[a-z0-9_-]{1,32}\\z")
    private static let attemptHashRE = pattern("^(?:|[0-9a-f]{16,64})\\z")
    private static let kindRE = pattern("^[a-z-]{0,32}\\z")
    private static let frameRE = pattern("^[A-Za-z0-9_.-]{1,80}:[0-9]{1,7}:[0-9]{1,7}\\z")
    private static let errorNameRE = pattern("^[A-Za-z]{1,40}\\z")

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
    private static func raw(_ x: Any?) -> String? {
        guard let s = x as? String, s.utf16.count <= FillReports.maxRawChars else { return nil }
        return s
    }

    private static let reportKeys = [
        "v", "stage", "outcome", "portal", "attemptHash",
        "gate", "controls", "confirmVia", "confirmMs", "auditRows", "auditRowsDropped", "error",
    ]
    private static let rowKeys = [
        "reason", "kind", "widget", "cls", "label", "name", "automationId", "autocomplete",
        "required", "options", "via", "band", "detail", "round", "ms",
    ]

    private static func auditRow(_ x: Any) -> [String: Any]? {
        guard let r = record(x), onlyKeys(r, rowKeys),
              let reason = oneOf(FillReports.rowReasons, r["reason"]),
              let widget = oneOf(FillReports.widgets, r["widget"]),
              let cls = oneOf(FillReports.classes, r["cls"]),
              let kind = shaped(kindRE, r["kind"]),
              let label = raw(r["label"]), let name = raw(r["name"]),
              let automationId = raw(r["automationId"]), let autocomplete = raw(r["autocomplete"]),
              BankValidator.isBool(r["required"]),
              let options = int(r["options"], 10_000) else { return nil }
        var out: [String: Any] = [
            "reason": reason, "kind": kind, "widget": widget, "cls": cls,
            "label": FillReports.clean(label, max: FillReports.maxLabel),
            "name": FillReports.cleanIdent(name),
            "automationId": FillReports.cleanIdent(automationId),
            "autocomplete": FillReports.cleanIdent(autocomplete),
            "required": BankValidator.isTrue(r["required"]),
            "options": options,
        ]
        if cls != "standard" && (out["label"] as? String != "" || out["name"] as? String != ""
            || out["automationId"] as? String != "" || out["autocomplete"] as? String != "") { return nil }
        if r["via"] != nil { guard let v = oneOf(FillReports.vias, r["via"]) else { return nil }; out["via"] = v }
        if r["band"] != nil { guard let v = oneOf(FillReports.bands, r["band"]) else { return nil }; out["band"] = v }
        if r["detail"] != nil, let v = oneOf(FillReports.details, r["detail"]) { out["detail"] = v }
        if r["round"] != nil { guard let v = int(r["round"], FillReports.maxRounds), v != 0 else { return nil }; out["round"] = v }
        if r["ms"] != nil { guard let v = int(r["ms"], FillReports.maxMs) else { return nil }; out["ms"] = v }
        return out
    }

    /// The submit report as kept (the JSON object the TypeScript validateSubmitReport returns), or nil.
    public static func validate(_ rawReport: Any?) -> [String: Any]? {
        guard let r = record(rawReport), onlyKeys(r, reportKeys),
              int(r["v"], 1) == 1, !BankValidator.isBool(r["v"]),
              JSONSerialization.isValidJSONObject(r),
              let bytes = try? JSONSerialization.data(withJSONObject: r), bytes.count <= maxReportBytes,
              let stage = oneOf(stages, r["stage"]),
              let outcome = oneOf(outcomes, r["outcome"]),
              let portal = shaped(portalRE, r["portal"]),
              let attemptHash = shaped(attemptHashRE, r["attemptHash"]) else { return nil }
        var out: [String: Any] = [
            "v": 1, "stage": stage, "outcome": outcome, "portal": portal, "attemptHash": attemptHash,
        ]
        if r["gate"] != nil {
            guard let g = oneOf(gates, r["gate"]) else { return nil }
            out["gate"] = g
        }
        if r["controls"] != nil {
            guard let c = record(r["controls"]), onlyKeys(c, ["count", "labels"]),
                  let count = int(c["count"], FillReports.maxCount),
                  let rawLabels = c["labels"] as? [Any], rawLabels.count <= maxControlLabels else { return nil }
            var labels: [String] = []
            for item in rawLabels {
                guard let s = raw(item) else { return nil }
                labels.append(FillReports.clean(s, max: maxControlLabel))
            }
            out["controls"] = ["count": count, "labels": labels] as [String: Any]
        }
        if r["confirmVia"] != nil {
            guard let v = oneOf(confirmVias, r["confirmVia"]) else { return nil }
            out["confirmVia"] = v
        }
        if r["confirmMs"] != nil {
            guard let ms = int(r["confirmMs"], FillReports.maxMs) else { return nil }
            out["confirmMs"] = ms
        }
        if r["auditRows"] != nil {
            guard let rawRows = r["auditRows"] as? [Any], rawRows.count <= maxAuditRows else { return nil }
            var rows: [[String: Any]] = []
            for item in rawRows {
                guard let v = auditRow(item) else { return nil }
                rows.append(v)
            }
            out["auditRows"] = rows
        }
        if r["auditRowsDropped"] != nil {
            guard let dropped = int(r["auditRowsDropped"], FillReports.maxCount) else { return nil }
            out["auditRowsDropped"] = dropped
        }
        if r["error"] != nil {
            guard let e = record(r["error"]), onlyKeys(e, ["name", "message", "at"]),
                  let at = e["at"] as? [Any], at.count <= 10,
                  let message = raw(e["message"]) else { return nil }
            var frames: [String] = []
            for a in at {
                guard let s = raw(a) else { return nil }
                if fits(frameRE, s) { frames.append(s) }
            }
            out["error"] = [
                "name": shaped(errorNameRE, e["name"]) ?? "Error",
                "message": FillReports.clean(message, max: FillReports.maxMessage),
                "at": Array(frames.prefix(FillReports.maxFrames)),
            ] as [String: Any]
        }
        return out
    }

    /// Reuses FillReports.validateMeta so host/topHost/version/build/dropped rules stay identical.
    public static func validateMeta(_ rawMeta: Any?) -> [String: Any]? {
        FillReports.validateMeta(rawMeta)
    }

    /// One submit-reports.jsonl line (newline-ended, keys sorted) for a validated report and meta.
    static func line(report: [String: Any], meta: [String: Any], source: Source, now: Date) throws -> Data {
        var o: [String: Any] = ["at": isoNow(now), "report": report, "source": source.rawValue]
        for k in ["host", "topHost", "version", "build", "dropped"] { o[k] = meta[k] }
        guard JSONSerialization.isValidJSONObject(o) else { throw BankError("submit report is not JSON") }
        var data = try JSONSerialization.data(withJSONObject: o, options: [.sortedKeys, .withoutEscapingSlashes])
        data.append(0x0A)
        return data
    }
}
