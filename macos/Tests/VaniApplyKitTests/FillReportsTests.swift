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

    private struct FakeContacts: ContactsRunning {
        let handler: @Sendable ([String: Any]) -> [String: Any]
        func run(_ request: [String: Any]) -> [String: Any] { handler(request) }
    }

    func testFillReportScrubsAllJarvisContactsBeforePersistence() throws {
        let store = BankStore(directory: try tempDir(self))
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        var report = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])

        var row = try XCTUnwrap((report["rows"] as? [[String: Any]])?.first)
        row["label"] = "Signed in as Zqjarvisgiven Zqjarvisfamily from Zqportland, Zqcanada (linkedin.com/in/zqjarvishandle)"
        row["name"] = "zqjarvisgiven_field"
        row["automationId"] = "field_zqportland"
        report["rows"] = [row]
        report["error"] = [
            "name": "Error",
            "message": "fill failed for Zqjarvisfamily in Zqportland (zqjarvishandle, Zqcanada)",
            "at": ["content.js:12:4"],
        ]

        let values: [String: String] = [
            "given_name": "Zqjarvisgiven",
            "family_name": "Zqjarvisfamily",
            "city": "Zqportland",
            "country": "Zqcanada",
            "linkedin": "https://www.linkedin.com/in/zqjarvishandle",
            "github": "zqjarvishandle",
        ]
        let fake = FakeContacts { req in
            switch req["op"] as? String {
            case "list":
                return ["keys": ["given_name", "family_name", "city", "country", "linkedin", "github", "phone"]]
            case "get":
                let key = req["key"] as? String ?? ""
                if let text = values[key] {
                    return ["key": key, "text": text]
                }
                return ["code": "E_JARVIS", "error": "inputs value is not stored"]
            default:
                return ["code": "E_BAD_REQUEST", "error": "unexpected op"]
            }
        }

        let reply = NativeProtocol.handle(["op": "fillReport", "report": report, "meta": meta],
                                          store: store, source: .chrome, contacts: fake)
        XCTAssertEqual(reply["ok"] as? Bool, true, "\(reply)")

        let file = store.directory.appendingPathComponent("fill-reports.jsonl")
        let persisted = try String(contentsOf: file, encoding: .utf8)
        for secret in ["Zqjarvisgiven", "Zqjarvisfamily", "Zqportland", "Zqcanada", "zqjarvishandle"] {
            XCTAssertFalse(persisted.contains(secret), "persisted fill report leaked Jarvis value \(secret): \(persisted)")
        }

        let written = try XCTUnwrap(JSONSerialization.jsonObject(with: try lines(file)[0]) as? [String: Any])
        let savedReport = try XCTUnwrap(written["report"] as? [String: Any])
        let savedRow = try XCTUnwrap((savedReport["rows"] as? [[String: Any]])?.first)
        XCTAssertEqual(savedRow["label"] as? String, "Signed in as [redacted] from [redacted], [redacted] ([redacted])")
        XCTAssertEqual(savedRow["name"] as? String, "", "identifier attribute holding Jarvis value is cleared")
        XCTAssertEqual(savedRow["automationId"] as? String, "", "automationId holding Jarvis value is cleared")
        let savedErr = try XCTUnwrap(savedReport["error"] as? [String: Any])
        XCTAssertEqual(savedErr["message"] as? String, "fill failed for [redacted] in [redacted] ([redacted], [redacted])")
    }

    func testFillReportDropsReportWhenJarvisIsUnreadable() throws {
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        var report = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal fill report" }?["in"] as? [String: Any])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])
        var row = try XCTUnwrap((report["rows"] as? [[String: Any]])?.first)
        row["label"] = "Zqjarvisgiven in Zqportland"
        report["rows"] = [row]

        // 1. list fails -> report is dropped, nothing written.
        let store1 = BankStore(directory: try tempDir(self))
        let listFail = FakeContacts { _ in ["status": "not_run", "code": "unavailable", "error": "jarvis serve did not answer"] }
        let r1 = NativeProtocol.handle(["op": "fillReport", "report": report, "meta": meta],
                                       store: store1, source: .chrome, contacts: listFail)
        XCTAssertEqual(r1["code"] as? String, "unavailable")
        XCTAssertFalse(FileManager.default.fileExists(atPath: store1.directory.appendingPathComponent("fill-reports.jsonl").path))

        // 2. get fails (not NotStored) -> report is dropped, nothing written.
        let store2 = BankStore(directory: try tempDir(self))
        let getFail = FakeContacts { req in
            if req["op"] as? String == "list" { return ["keys": ["given_name"]] }
            return ["status": "not_run", "code": "unavailable", "error": "jarvis serve did not answer"]
        }
        let r2 = NativeProtocol.handle(["op": "fillReport", "report": report, "meta": meta],
                                       store: store2, source: .chrome, contacts: getFail)
        XCTAssertEqual(r2["code"] as? String, "unavailable")
        XCTAssertFalse(FileManager.default.fileExists(atPath: store2.directory.appendingPathComponent("fill-reports.jsonl").path))

        // 3. jarvis.json present (broken/moved binary) with nil contacts -> fails closed, nothing written.
        let store3 = BankStore(directory: try tempDir(self))
        try Data(#"{"binary":"/nonexistent/jarvis","root":"/nonexistent"}"#.utf8)
            .write(to: store3.directory.appendingPathComponent(JarvisLocation.fileName))
        let r3 = NativeProtocol.handle(["op": "fillReport", "report": report, "meta": meta],
                                       store: store3, source: .chrome, contacts: nil)
        XCTAssertEqual(r3["code"] as? String, "unavailable")
        XCTAssertFalse(FileManager.default.fileExists(atPath: store3.directory.appendingPathComponent("fill-reports.jsonl").path))

        // 4. VANI_JARVIS_* env set with nil contacts -> fails closed.
        let envFail = FillReports.loadJarvisScrubStrings(
            storeDirectory: try tempDir(self),
            contacts: nil,
            environment: ["VANI_JARVIS_BINARY": "/opt/jarvis/bin/jarvis"]
        )
        if case .success = envFail { XCTFail("expected fail-closed error when VANI_JARVIS_* is set and contacts is nil") }

        // 5. Timeout exceeded during Jarvis reads -> fails closed.
        let start = Date()
        var tick = 0
        let slowContacts = FakeContacts { req in
            if req["op"] as? String == "list" { return ["keys": ["given_name"]] }
            return ["key": "given_name", "text": "Zqjarvisgiven"]
        }
        let timedOut = FillReports.loadJarvisScrubStrings(
            storeDirectory: try tempDir(self),
            contacts: slowContacts,
            environment: [:],
            timeout: 15,
            now: {
                tick += 1
                return tick <= 1 ? start : start.addingTimeInterval(20)
            }
        )
        if case .success = timedOut { XCTFail("expected fail-closed error on Jarvis timeout") }

        // 6. Safari agent returns code "unsupported" when Jarvis is not configured locally -> succeeds without dropping.
        let store4 = BankStore(directory: try tempDir(self))
        let unsupported = FakeContacts { _ in ContactsOp.unsupportedReply }
        let r4 = NativeProtocol.handle(["op": "fillReport", "report": report, "meta": meta],
                                       store: store4, source: .safari, contacts: unsupported)
        XCTAssertEqual(r4["ok"] as? Bool, true, "\(r4)")
        XCTAssertTrue(FileManager.default.fileExists(atPath: store4.directory.appendingPathComponent("fill-reports.jsonl").path))
    }
}

private extension ISO8601DateFormatter {
    static var fractional: ISO8601DateFormatter {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }
}
