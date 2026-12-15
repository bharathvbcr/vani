import Foundation
import XCTest
@testable import VaniApplyKit

/// The fill report check and its log, against the vectors the extension pins (extension/test/vectors/fill-report.json).
final class FillReportsTests: XCTestCase {
    func vectors() throws -> [String: Any] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("extension/test/vectors/fill-report.json")
        return try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
    }

    func canon(_ x: Any) throws -> String {
        let data = try JSONSerialization.data(withJSONObject: x, options: [.sortedKeys, .withoutEscapingSlashes, .fragmentsAllowed])
        return String(decoding: data, as: UTF8.self)
    }

    func expect(_ got: [String: Any]?, _ out: Any?, _ name: String) throws {
        if out == nil || out is NSNull {
            XCTAssertNil(got, name)
        } else {
            XCTAssertEqual(try got.map(canon), try canon(out!), name)
        }
    }

    func roundTrip(_ req: Any, _ store: BankStore) throws -> [String: Any] {
        let data = try JSONSerialization.data(withJSONObject: req)
        let reply = NativeProtocol.handle(try JSONSerialization.jsonObject(with: data), store: store, source: .chrome)
        return try JSONSerialization.jsonObject(with: JSONSerialization.data(withJSONObject: reply)) as! [String: Any]
    }

    func lines(_ url: URL) throws -> [Data] {
        try Data(contentsOf: url).split(separator: 0x0A, omittingEmptySubsequences: true).map { Data($0) }
    }

    func fullCase() throws -> (report: [String: Any], meta: [String: Any]) {
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        let full = try XCTUnwrap(cases.first { $0["name"] as? String == "full report" })
        let metas = try XCTUnwrap(v["meta"] as? [[String: Any]])
        return (try XCTUnwrap(FillReports.validate(full["in"])), try XCTUnwrap(FillReports.validateMeta(metas[0]["in"])))
    }

    func testReportVectors() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        XCTAssertGreaterThan(cases.count, 20, "vector file looks truncated")
        for c in cases { try expect(FillReports.validate(c["in"]), c["out"], c["name"] as? String ?? "") }
    }

    func testMetaVectors() throws {
        let metas = try XCTUnwrap(try vectors()["meta"] as? [[String: Any]])
        XCTAssertGreaterThan(metas.count, 4)
        for c in metas { try expect(FillReports.validateMeta(c["in"]), c["out"], c["name"] as? String ?? "") }
    }

    func testAdversarialShapes() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        let base = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        func with(_ k: String, _ v: Any) -> [String: Any] { var b = base; b[k] = v; return b }
        XCTAssertNotNil(FillReports.validate(base))
        XCTAssertNil(FillReports.validate(nil))
        XCTAssertNil(FillReports.validate([Any]()))
        XCTAssertNil(FillReports.validate(with("filled", true)), "a boolean is not an integer")
        XCTAssertNil(FillReports.validate(with("filled", 1.5)))
        XCTAssertNil(FillReports.validate(with("filled", NSNull())))
        XCTAssertNil(FillReports.validate(with("rows", [NSNull()])))
        XCTAssertNil(FillReports.validate(with("v", true)))
        XCTAssertNil(FillReports.validate(with("portal", "workday\n")), "a trailing newline is not a portal id")
        XCTAssertNil(FillReports.validate(with("extra", 1)))
        var row = try XCTUnwrap((base["rows"] as? [[String: Any]])?.first)
        row["kind"] = "select\n"
        XCTAssertNil(FillReports.validate(with("rows", [row])))
        row["kind"] = "select"
        row["label"] = String(repeating: "a", count: 8001)
        XCTAssertNil(FillReports.validate(with("rows", [row])))
        row["label"] = "x"
        row["via"] = NSNull()
        XCTAssertNil(FillReports.validate(with("rows", [row])), "a null optional is not an absent one")
        // Over the host's byte bound with every string inside its own bound.
        row.removeValue(forKey: "via")
        row["label"] = String(repeating: "a", count: 7000)
        XCTAssertNil(FillReports.validate(with("rows", Array(repeating: row, count: 7))))
    }

    func testLearnedRowsAndBankReadTiming() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        let base = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        var row = try XCTUnwrap((base["rows"] as? [[String: Any]])?.first)
        row["reason"] = "learned"
        row["label"] = "Reach me at jane.doe@example.com or 555 123 4567"
        var capture = base
        capture["trigger"] = "capture"
        capture["rows"] = [row]
        let kept = try XCTUnwrap(FillReports.validate(capture))
        let keptRow = try XCTUnwrap((kept["rows"] as? [[String: Any]])?.first)
        XCTAssertEqual(keptRow["label"] as? String, "Reach me at [email] or [number]", "a learned row is scrubbed like any other")
        row["reason"] = "learnt"
        capture["rows"] = [row]
        XCTAssertNil(FillReports.validate(capture), "an unknown reason is refused")
        capture["rows"] = [base["rows"] as Any]
        capture["trigger"] = "captured"
        XCTAssertNil(FillReports.validate(capture), "an unknown trigger is refused")

        let ms: [String: Any] = ["total": 9400, "firstWrite": 6100, "bank": 2100, "scan": 120, "meaning": 5900, "contacts": 800, "choose": 0, "rounds": [Any]()]
        func timed(_ extra: [String: Any]) -> [String: Any] {
            var r = base
            r["ms"] = ms.merging(extra) { _, new in new }
            return r
        }
        XCTAssertNotNil(FillReports.validate(timed([:])), "an older build sends neither field")
        XCTAssertNotNil(FillReports.validate(timed(["bankNative": 1900, "bankChunks": 3])))
        XCTAssertNotNil(FillReports.validate(timed(["bankNative": 0, "bankChunks": 1])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": 1900])), "native time needs its chunk count")
        XCTAssertNil(FillReports.validate(timed(["bankChunks": 3])), "a chunk count needs its native time")
        XCTAssertNil(FillReports.validate(timed(["bankNative": -1, "bankChunks": 3])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": 1.5, "bankChunks": 3])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": 600_001, "bankChunks": 3])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": "1900", "bankChunks": 3])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": true, "bankChunks": 3])), "a boolean is not an integer")
        XCTAssertNil(FillReports.validate(timed(["bankNative": 10, "bankChunks": 0])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": 10, "bankChunks": 1001])))
        XCTAssertNil(FillReports.validate(timed(["bankNative": NSNull(), "bankChunks": 3])), "a null is not an absent field")
    }

    func testCleanIsAsTheContractSays() {
        XCTAssertEqual(FillReports.clean("  a\u{200B}\u{00A0}b\t c ", max: 200), "a b c")
        XCTAssertEqual(FillReports.clean("call 555 123 4567 now, room 12-34", max: 200), "call [number] now, room 12-34")
        XCTAssertEqual(FillReports.clean("a@b.co and c@d.org", max: 200), "[email] and [email]")
        XCTAssertEqual(FillReports.clean("abc def", max: 4), "abc")
        XCTAssertEqual(FillReports.clean("\u{1F600}\u{1F600}\u{1F600}", max: 2), "\u{1F600}\u{1F600}")
        XCTAssertEqual(FillReports.cleanIdent("a b"), "")
        XCTAssertEqual(FillReports.cleanIdent("a[0].b:c-d_e"), "a[0].b:c-d_e")
    }

    func testLineMatchesTheVector() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        let at = try XCTUnwrap(ISO8601DateFormatter.fractional.date(from: "2026-12-03T20:00:00.000Z"))
        try store.logFillReport(report: report, meta: meta, source: .chrome, now: at)
        let written = try lines(store.directory.appendingPathComponent("fill-reports.jsonl"))
        XCTAssertEqual(written.count, 1)
        let line = try XCTUnwrap(try vectors()["line"] as? [String: Any])
        let got = try JSONSerialization.jsonObject(with: written[0])
        XCTAssertEqual(try canon(got), try canon(try XCTUnwrap(line["value"])))
        XCTAssertEqual(String(decoding: written[0], as: UTF8.self), try canon(got), "keys are sorted and slashes are not escaped")
    }

    func testFileModeIs0600() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        try store.logFillReport(report: report, meta: meta, source: .app)
        let mode = try FileManager.default.attributesOfItem(
            atPath: store.directory.appendingPathComponent("fill-reports.jsonl").path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(mode?.intValue, 0o600)
    }

    func testProtocolRoundTrip() throws {
        let store = BankStore(directory: try tempDir(self))
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        let full = try XCTUnwrap(cases.first { $0["name"] as? String == "full report" }?["in"])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])
        let ok = try roundTrip(["op": "fillReport", "report": full, "meta": meta], store)
        XCTAssertEqual(ok["ok"] as? Bool, true)
        let file = store.directory.appendingPathComponent("fill-reports.jsonl")
        XCTAssertEqual(try lines(file).count, 1)
        let written = try XCTUnwrap(JSONSerialization.jsonObject(with: lines(file)[0]) as? [String: Any])
        XCTAssertEqual(written["source"] as? String, "chrome")

        var bad = try XCTUnwrap(full as? [String: Any])
        bad["surprise"] = 1
        for req: [String: Any] in [
            ["op": "fillReport", "report": bad, "meta": meta],
            ["op": "fillReport", "report": full, "meta": ["host": "a/b"]],
            ["op": "fillReport", "report": full],
            ["op": "fillReport", "meta": meta],
            ["op": "fillReport", "report": "x", "meta": meta],
        ] {
            let r = try roundTrip(req, store)
            XCTAssertEqual(r["code"] as? String, "bad_request")
            XCTAssertNotNil(r["error"])
        }
        XCTAssertEqual(try lines(file).count, 1, "a refused report writes nothing")
        XCTAssertFalse(FileManager.default.fileExists(atPath: store.directory.appendingPathComponent("activity.jsonl").path),
                       "a fill report is not an activity entry")
    }

    func testRotationKeepsTwoGenerations() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        let file = store.directory.appendingPathComponent("fill-reports.jsonl")
        let old = store.directory.appendingPathComponent("fill-reports.1.jsonl")
        let one = try FillReports.line(report: report, meta: meta, source: .chrome, now: Date()).count
        let cap = one * 2 + 1
        for _ in 0..<2 { try store.logFillReport(report: report, meta: meta, source: .chrome, maxBytes: cap) }
        XCTAssertFalse(FileManager.default.fileExists(atPath: old.path))
        try store.logFillReport(report: report, meta: meta, source: .safari, maxBytes: cap)
        XCTAssertEqual(try lines(old).count, 2)
        XCTAssertEqual(try lines(file).count, 1)
        for _ in 0..<5 { try store.logFillReport(report: report, meta: meta, source: .chrome, maxBytes: cap) }
        XCTAssertLessThanOrEqual(try lines(file).count, 2)
        XCTAssertLessThanOrEqual(try lines(old).count, 2)
        let names = try FileManager.default.contentsOfDirectory(atPath: store.directory.path).filter { $0.hasPrefix("fill-reports") }
        XCTAssertEqual(Set(names), ["fill-reports.jsonl", "fill-reports.1.jsonl", "fill-reports.lock"])
        let mode = try FileManager.default.attributesOfItem(atPath: old.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(mode?.intValue, 0o600)
    }

    func testDefaultCapIsTwoMiB() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        let file = store.directory.appendingPathComponent("fill-reports.jsonl")
        let one = try FillReports.line(report: report, meta: meta, source: .chrome, now: Date()).count
        try Data(repeating: 0x0A, count: 2 * 1024 * 1024 - one).write(to: file)
        try store.logFillReport(report: report, meta: meta, source: .chrome)
        XCTAssertFalse(FileManager.default.fileExists(atPath: store.directory.appendingPathComponent("fill-reports.1.jsonl").path),
                       "exactly at the cap does not rotate")
        try store.logFillReport(report: report, meta: meta, source: .chrome)
        XCTAssertTrue(FileManager.default.fileExists(atPath: store.directory.appendingPathComponent("fill-reports.1.jsonl").path))
        XCTAssertEqual(try lines(file).count, 1)
    }

    func testSymlinkAndNonRegularPathsAreRefused() throws {
        let (report, meta) = try fullCase()
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        let target = dir.appendingPathComponent("victim.txt")
        try Data("keep\n".utf8).write(to: target)
        let file = dir.appendingPathComponent("fill-reports.jsonl")
        try FileManager.default.createSymbolicLink(at: file, withDestinationURL: target)
        XCTAssertThrowsError(try store.logFillReport(report: report, meta: meta, source: .chrome))
        XCTAssertEqual(try Data(contentsOf: target), Data("keep\n".utf8))
        let reply = NativeProtocol.handle(["op": "fillReport", "report": try vectors()["cases"] as Any], store: store, source: .chrome)
        XCTAssertNotNil(reply["error"])

        let dir2 = try tempDir(self)
        let store2 = BankStore(directory: dir2)
        try FileManager.default.createDirectory(at: dir2.appendingPathComponent("fill-reports.jsonl"), withIntermediateDirectories: false)
        XCTAssertThrowsError(try store2.logFillReport(report: report, meta: meta, source: .chrome))
    }

    func testConcurrentWritersLeaveWholeLines() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        let failures = NSLock()
        var failed = 0
        DispatchQueue.concurrentPerform(iterations: 2) { w in
            for _ in 0..<200 {
                do { try store.logFillReport(report: report, meta: meta, source: w == 0 ? .chrome : .safari, maxBytes: 64 * 1024) }
                catch { failures.lock(); failed += 1; failures.unlock() }
            }
        }
        XCTAssertEqual(failed, 0)
        let dir = store.directory
        var total = 0
        for name in ["fill-reports.jsonl", "fill-reports.1.jsonl"] {
            let url = dir.appendingPathComponent(name)
            guard FileManager.default.fileExists(atPath: url.path) else { continue }
            let raw = try Data(contentsOf: url)
            XCTAssertEqual(raw.last, 0x0A, name)
            for l in try lines(url) {
                XCTAssertNotNil(try JSONSerialization.jsonObject(with: l) as? [String: Any], name)
                total += 1
            }
        }
        XCTAssertGreaterThan(total, 0)
    }

    func testWithheldPersonalRowValidates() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        let base = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        var row = try XCTUnwrap((base["rows"] as? [[String: Any]])?.first)
        row["cls"] = "standard"
        row["label"] = ""
        row["name"] = ""
        row["automationId"] = ""
        row["autocomplete"] = "street-address"
        var report = base
        report["rows"] = [row]
        let kept = try XCTUnwrap(FillReports.validate(report))
        let keptRow = try XCTUnwrap((kept["rows"] as? [[String: Any]])?.first)
        XCTAssertEqual(keptRow["label"] as? String, "")
        XCTAssertEqual(keptRow["name"] as? String, "")
        XCTAssertEqual(keptRow["automationId"] as? String, "")
        XCTAssertEqual(keptRow["autocomplete"] as? String, "street-address")
    }

    func testActivityLogIsUnchanged() throws {
        let store = BankStore(directory: try tempDir(self), maxActivityBytes: 400)
        for _ in 0..<6 { try store.log(ActivityEntry(source: .chrome, event: .fill, host: "a.example", counts: ["filled": 1])) }
        let dir = store.directory
        XCTAssertTrue(FileManager.default.fileExists(atPath: dir.appendingPathComponent("activity.1.jsonl").path))
        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.appendingPathComponent("fill-reports.jsonl").path))
        let kept = try lines(dir.appendingPathComponent("activity.jsonl")).count + lines(dir.appendingPathComponent("activity.1.jsonl")).count
        XCTAssertEqual(try store.recentActivity().count, kept)
        XCTAssertGreaterThan(kept, 0)
        XCTAssertLessThan(kept, 7)
    }

    func testSensitiveRowsRejectNonEmptyAttributes() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        let base = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        let cleanRow: [String: Any] = [
            "reason": "manual", "kind": "text", "widget": "native", "cls": "self_id",
            "label": "", "name": "", "automationId": "", "autocomplete": "", "required": false, "options": 0,
        ]
        for cls in ["self_id", "secret"] {
            var okRow = cleanRow
            okRow["cls"] = cls
            var okReport = base
            okReport["rows"] = [okRow]
            XCTAssertNotNil(FillReports.validate(okReport))
            for (attr, val) in [("label", "Gender"), ("name", "gender"), ("automationId", "genderDD"), ("autocomplete", "bday")] {
                var badRow = okRow
                badRow[attr] = val
                var badReport = base
                badReport["rows"] = [badRow]
                XCTAssertNil(FillReports.validate(badReport), "\(cls) with non-empty \(attr) must be rejected")
            }
        }
    }

    private final class StubContacts: ContactsRunning, @unchecked Sendable {
        private let lock = NSLock()
        private var values: [String: String]
        private var failError: String?
        private(set) var getCalls = 0

        init(values: [String: String], failError: String? = nil) {
            self.values = values
            self.failError = failError
        }

        func set(_ key: String, _ value: String) {
            lock.withLock { values[key] = value }
        }

        func run(_ request: [String: Any]) -> [String: Any] {
            let op = request["op"] as? String ?? ""
            return lock.withLock {
                if op == "put" {
                    if let key = request["key"] as? String, let text = request["text"] as? String {
                        values[key] = text
                    }
                    return ["stored": true]
                }
                if op == "import" {
                    if let items = request["items"] as? [[String: Any]] {
                        for item in items {
                            if let key = item["key"] as? String, let text = item["text"] as? String {
                                values[key] = text
                            }
                        }
                        return ["stored": items.compactMap { $0["key"] as? String }]
                    }
                    return ["stored": [String]()]
                }
                if op == "get" {
                    getCalls += 1
                    if let failError {
                        return ["status": "not_run", "error": failError, "code": "unavailable"]
                    }
                    if let key = request["key"] as? String, let text = values[key] {
                        return ["key": key, "text": text]
                    }
                    return ["status": "missing"]
                }
                return ["status": "not_run", "code": "unsupported"]
            }
        }
    }

    private func writeValidJarvisConfig(in dir: URL, bankPath: String = "") throws {
        let bin = dir.appendingPathComponent("jarvis-bin")
        try Data("#!/bin/sh\nexit 0\n".utf8).write(to: bin)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: bin.path)
        let root = dir.appendingPathComponent("jarvis-root")
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        var obj: [String: Any] = ["binary": bin.path, "root": root.path]
        if !bankPath.isEmpty { obj["bank"] = bankPath }
        let data = try JSONSerialization.data(withJSONObject: obj)
        try data.write(to: dir.appendingPathComponent(JarvisLocation.fileName), options: .atomic)
    }

    func testFillReportScrubsUnfetchedJarvisContactsAndBankWords() throws {
        FillReportContactsCache.shared.clear()
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        try writeValidJarvisConfig(in: dir)

        let stub = StubContacts(values: [
            "given_name": "Zqjarvisgiven",
            "family_name": "Zqjarvisfamily",
            "email": "zqjarvis@example.invalid",
            "phone": "+1 555 010 9988",
            "city": "Zqjarviscity",
            "country": "Zqjarviscountry",
            "github": "https://github.com/zqjarvishandle",
            "linkedin": "https://www.linkedin.com/in/zqjarvislink",
        ])

        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        var report = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])

        report["rows"] = [
            [
                "reason": "no_match", "kind": "text", "widget": "native", "cls": "standard",
                "label": "Welcome Zqjarvisgiven Zqjarvisfamily from Zqjarviscity, Zqjarviscountry (zqjarvishandle)",
                "name": "user_Zqjarvisgiven_field",
                "automationId": "profileZqjarvislinkId",
                "autocomplete": "zqjarviscity",
                "required": false, "options": 0,
            ],
        ]
        report["error"] = [
            "name": "Error",
            "message": "Failed for Zqjarvisgiven in Zqjarviscity, Zqjarviscountry via zqjarvishandle or zqjarvis@example.invalid or +1 555 010 9988",
            "at": [String](),
        ]

        let reply = NativeProtocol.handle(
            ["op": "fillReport", "report": report, "meta": meta],
            store: store,
            source: .chrome,
            contacts: stub
        )
        XCTAssertEqual(reply["ok"] as? Bool, true)

        let file = dir.appendingPathComponent("fill-reports.jsonl")
        let raw = try String(contentsOf: file, encoding: .utf8)
        for sentinel in ["Zqjarvisgiven", "Zqjarvisfamily", "zqjarvis@example.invalid", "555 010 9988", "Zqjarviscity", "Zqjarviscountry", "zqjarvishandle", "zqjarvislink"] {
            XCTAssertFalse(raw.localizedCaseInsensitiveContains(sentinel), "fill-reports.jsonl must not contain \(sentinel)")
        }
        let written = try XCTUnwrap(JSONSerialization.jsonObject(with: try lines(file)[0]) as? [String: Any])
        let writtenReport = try XCTUnwrap(written["report"] as? [String: Any])
        let writtenRow = try XCTUnwrap((writtenReport["rows"] as? [[String: Any]])?.first)
        XCTAssertEqual(writtenRow["name"] as? String, "")
        XCTAssertEqual(writtenRow["automationId"] as? String, "")
        XCTAssertEqual(writtenRow["autocomplete"] as? String, "")
        XCTAssertTrue((writtenRow["label"] as? String ?? "").contains("[you]"))
        let writtenErr = try XCTUnwrap(writtenReport["error"] as? [String: Any])
        XCTAssertTrue((writtenErr["message"] as? String ?? "").contains("[you]"))
    }

    func testFillReportFailsClosedWhenJarvisBrokenOrUnreadableAndAllowsAbsentWithBankScrub() throws {
        FillReportContactsCache.shared.clear()
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        var report = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])
        report["rows"] = [[
            "reason": "no_match", "kind": "text", "widget": "native", "cls": "standard",
            "label": "Hello Zqbankname, enter your answer",
            "name": "", "automationId": "", "autocomplete": "", "required": false, "options": 0,
        ]]

        // 1. Broken jarvis.json fails closed without writing fill-reports.jsonl.
        let brokenDir = try tempDir(self)
        let brokenStore = BankStore(directory: brokenDir)
        try Data("{not valid json".utf8).write(to: brokenDir.appendingPathComponent(JarvisLocation.fileName))
        let brokenReply = NativeProtocol.handle(
            ["op": "fillReport", "report": report, "meta": meta],
            store: brokenStore,
            source: .chrome
        )
        XCTAssertEqual(brokenReply["code"] as? String, "unavailable")
        XCTAssertFalse(FileManager.default.fileExists(atPath: brokenDir.appendingPathComponent("fill-reports.jsonl").path))

        // 2. Configured Jarvis whose contacts backend fails also fails closed without writing.
        let downDir = try tempDir(self)
        let downStore = BankStore(directory: downDir)
        try writeValidJarvisConfig(in: downDir)
        let downStub = StubContacts(values: [:], failError: "jarvis serve did not answer")
        let downReply = NativeProtocol.handle(
            ["op": "fillReport", "report": report, "meta": meta],
            store: downStore,
            source: .chrome,
            contacts: downStub
        )
        XCTAssertEqual(downReply["code"] as? String, "unavailable")
        XCTAssertFalse(FileManager.default.fileExists(atPath: downDir.appendingPathComponent("fill-reports.jsonl").path))

        // 3. Absent Jarvis persists with bank-only scrubbing.
        let absentDir = try tempDir(self)
        let absentStore = BankStore(directory: absentDir)
        let bank = Bank(answers: [
            "first name": Answer(key: "first name", labels: ["First name"], kind: .text, value: ["Zqbankname"],
                                 sensitivity: .standard, signatures: [], uses: 1, fills: 0, updatedAt: isoNow(), review: false),
        ])
        _ = try absentStore.put(baseRev: 0, bank: try bank.jsonObject())
        let absentReply = NativeProtocol.handle(
            ["op": "fillReport", "report": report, "meta": meta],
            store: absentStore,
            source: .chrome
        )
        XCTAssertEqual(absentReply["ok"] as? Bool, true)
        let written = try String(contentsOf: absentDir.appendingPathComponent("fill-reports.jsonl"), encoding: .utf8)
        XCTAssertFalse(written.contains("Zqbankname"))
        XCTAssertTrue(written.contains("[you]"))
    }

    func testFillReportContactsCacheReusesAndInvalidatesOnPutImportAndConfigChange() throws {
        FillReportContactsCache.shared.clear()
        let dir = try tempDir(self)
        let store = BankStore(directory: dir)
        try writeValidJarvisConfig(in: dir)

        let stub = StubContacts(values: ["city": "Zqcityone"])
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        var report = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])

        func sendReport(label: String) -> [String: Any] {
            report["rows"] = [[
                "reason": "no_match", "kind": "text", "widget": "native", "cls": "standard",
                "label": label, "name": "", "automationId": "", "autocomplete": "", "required": false, "options": 0,
            ]]
            return NativeProtocol.handle(["op": "fillReport", "report": report, "meta": meta], store: store, source: .chrome, contacts: stub)
        }

        XCTAssertEqual(sendReport(label: "Near Zqcityone")["ok"] as? Bool, true)
        let afterFirst = stub.getCalls
        XCTAssertGreaterThan(afterFirst, 0)

        // Second fillReport reuses cached Jarvis contacts without calling contacts.get again.
        XCTAssertEqual(sendReport(label: "Also Zqcityone")["ok"] as? Bool, true)
        XCTAssertEqual(stub.getCalls, afterFirst)

        // contacts put invalidates the cache.
        _ = NativeProtocol.handle(["op": "contacts", "request": ["op": "put", "key": "city", "text": "Zqcitytwo"]], store: store, source: .chrome, contacts: stub)
        XCTAssertEqual(sendReport(label: "Near Zqcitytwo")["ok"] as? Bool, true)
        XCTAssertGreaterThan(stub.getCalls, afterFirst)
        let afterPut = stub.getCalls

        // contacts import invalidates the cache.
        _ = NativeProtocol.handle(["op": "contacts", "request": ["op": "import", "items": [["key": "city", "text": "Zqcitythree"]]]], store: store, source: .chrome, contacts: stub)
        XCTAssertEqual(sendReport(label: "Near Zqcitythree")["ok"] as? Bool, true)
        XCTAssertGreaterThan(stub.getCalls, afterPut)
        let afterImport = stub.getCalls

        // Changing jarvis.json invalidates the cache even without put/import.
        let bankFile = dir.appendingPathComponent("alt-jarvis-bank.db")
        try Data().write(to: bankFile)
        try writeValidJarvisConfig(in: dir, bankPath: bankFile.path)
        stub.set("city", "Zqcityfour")
        XCTAssertEqual(sendReport(label: "Near Zqcityfour")["ok"] as? Bool, true)
        XCTAssertGreaterThan(stub.getCalls, afterImport)

        let raw = try String(contentsOf: dir.appendingPathComponent("fill-reports.jsonl"), encoding: .utf8)
        for sentinel in ["Zqcityone", "Zqcitytwo", "Zqcitythree", "Zqcityfour"] {
            XCTAssertFalse(raw.contains(sentinel), "fill-reports.jsonl must not contain \(sentinel)")
        }
    }

    func testSubmitBlockValidation() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        let base = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        func withSubmit(_ s: Any) -> [String: Any] {
            var r = base
            r["trigger"] = "submit"
            r["rows"] = [Any]()
            r["submit"] = s
            return r
        }
        XCTAssertNotNil(FillReports.validate(withSubmit(["outcome": "confirmed", "controls": 1, "confirmVia": "url", "confirmMs": 350])))
        XCTAssertNotNil(FillReports.validate(withSubmit(["outcome": "blocked", "gate": "readback", "controls": 1])))
        XCTAssertNotNil(FillReports.validate(withSubmit(["outcome": "unconfirmed", "confirmVia": "none", "confirmMs": 4000, "postClickMissed": 3])))
        XCTAssertNil(FillReports.validate(withSubmit(["outcome": "confirmed", "url": "https://jobs.example/secret"])))
        XCTAssertNil(FillReports.validate(withSubmit(["outcome": "blocked", "gate": "unknown"])))
        XCTAssertNil(FillReports.validate(withSubmit(["outcome": "confirmed", "confirmVia": "unknown"])))
        XCTAssertNil(FillReports.validate(withSubmit(["outcome": "confirmed", "controls": true])))
        XCTAssertNil(FillReports.validate(withSubmit(["outcome": "confirmed", "confirmMs": NSNull()])))
        XCTAssertNil(FillReports.validate(withSubmit(NSNull())))
    }
}

private extension ISO8601DateFormatter {
    static var fractional: ISO8601DateFormatter {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }
}
