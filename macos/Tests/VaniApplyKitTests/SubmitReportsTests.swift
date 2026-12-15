import Foundation
import XCTest
@testable import VaniApplyKit

/// The submit report validator and rotating log, pinned against extension/test/vectors/submit-report.json.
final class SubmitReportsTests: XCTestCase {
    func vectors() throws -> [String: Any] {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("extension/test/vectors/submit-report.json")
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
        return (try XCTUnwrap(SubmitReports.validate(full["in"])), try XCTUnwrap(SubmitReports.validateMeta(metas[0]["in"])))
    }

    func testReportVectors() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        XCTAssertGreaterThanOrEqual(cases.count, 20, "vector file looks truncated")
        for c in cases { try expect(SubmitReports.validate(c["in"]), c["out"], c["name"] as? String ?? "") }
    }

    func testMetaVectors() throws {
        let metas = try XCTUnwrap(try vectors()["meta"] as? [[String: Any]])
        XCTAssertGreaterThanOrEqual(metas.count, 4)
        for c in metas { try expect(SubmitReports.validateMeta(c["in"]), c["out"], c["name"] as? String ?? "") }
    }

    func testAdversarialShapes() throws {
        let cases = try XCTUnwrap(try vectors()["cases"] as? [[String: Any]])
        let base = try XCTUnwrap(cases.first { $0["name"] as? String == "minimal gate blocked report" }?["in"] as? [String: Any])
        func with(_ k: String, _ v: Any) -> [String: Any] { var b = base; b[k] = v; return b }
        XCTAssertNotNil(SubmitReports.validate(base))
        XCTAssertNil(SubmitReports.validate(nil))
        XCTAssertNil(SubmitReports.validate([Any]()))
        XCTAssertNil(SubmitReports.validate(with("v", true)))
        XCTAssertNil(SubmitReports.validate(with("confirmMs", true)))
        XCTAssertNil(SubmitReports.validate(with("confirmMs", NSNull())))
        XCTAssertNil(SubmitReports.validate(with("portal", "workday\n")))
        XCTAssertNil(SubmitReports.validate(with("attemptHash", "0123456789abcdef\n")))
        XCTAssertNil(SubmitReports.validate(with("extra", 1)))
        let bigRow: [String: Any] = [
            "reason": "empty_required", "kind": "text", "widget": "native", "cls": "standard",
            "label": String(repeating: "a", count: 5000), "name": "", "automationId": "", "autocomplete": "",
            "required": true, "options": 0,
        ]
        XCTAssertNil(SubmitReports.validate(with("auditRows", Array(repeating: bigRow, count: 5))))
    }

    func testLineMatchesTheVector() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        let at = try XCTUnwrap(ISO8601DateFormatter.submitFractional.date(from: "2026-12-15T08:00:00.000Z"))
        try store.logSubmitReport(report: report, meta: meta, source: .chrome, now: at)
        let written = try lines(store.directory.appendingPathComponent("submit-reports.jsonl"))
        XCTAssertEqual(written.count, 1)
        let line = try XCTUnwrap(try vectors()["line"] as? [String: Any])
        let got = try JSONSerialization.jsonObject(with: written[0])
        XCTAssertEqual(try canon(got), try canon(try XCTUnwrap(line["value"])))
        XCTAssertEqual(String(decoding: written[0], as: UTF8.self), try canon(got), "keys are sorted and slashes are not escaped")
    }

    func testProtocolRoundTripAndRefusals() throws {
        let store = BankStore(directory: try tempDir(self))
        let v = try vectors()
        let cases = try XCTUnwrap(v["cases"] as? [[String: Any]])
        let full = try XCTUnwrap(cases.first { $0["name"] as? String == "full report" }?["in"])
        let meta = try XCTUnwrap((v["meta"] as? [[String: Any]])?[0]["in"])
        let ok = try roundTrip(["op": "submitReport", "report": full, "meta": meta], store)
        XCTAssertEqual(ok["ok"] as? Bool, true)
        let file = store.directory.appendingPathComponent("submit-reports.jsonl")
        XCTAssertEqual(try lines(file).count, 1)
        XCTAssertFalse(FileManager.default.fileExists(atPath: store.directory.appendingPathComponent("fill-reports.jsonl").path),
                       "submitReport must not write to fill-reports.jsonl")

        var bad = try XCTUnwrap(full as? [String: Any])
        bad["url"] = "https://example.com"
        for req: [String: Any] in [
            ["op": "submitReport", "report": bad, "meta": meta],
            ["op": "submitReport", "report": full, "meta": ["host": "a/b"]],
            ["op": "submitReport", "report": full],
            ["op": "submitReport", "meta": meta],
        ] {
            let r = try roundTrip(req, store)
            XCTAssertEqual(r["code"] as? String, "bad_request")
            XCTAssertNotNil(r["error"])
        }
        XCTAssertEqual(try lines(file).count, 1, "a refused submit report writes nothing")
    }

    func testRotationSymlinkRefusalAndConcurrentWriters() throws {
        let store = BankStore(directory: try tempDir(self))
        let (report, meta) = try fullCase()
        let file = store.directory.appendingPathComponent("submit-reports.jsonl")
        let old = store.directory.appendingPathComponent("submit-reports.1.jsonl")
        let one = try SubmitReports.line(report: report, meta: meta, source: .chrome, now: Date()).count
        let cap = one * 2 + 1
        for _ in 0..<2 { try store.logSubmitReport(report: report, meta: meta, source: .chrome, maxBytes: cap) }
        XCTAssertFalse(FileManager.default.fileExists(atPath: old.path))
        try store.logSubmitReport(report: report, meta: meta, source: .safari, maxBytes: cap)
        XCTAssertEqual(try lines(old).count, 2)
        XCTAssertEqual(try lines(file).count, 1)
        let mode = try FileManager.default.attributesOfItem(atPath: file.path)[.posixPermissions] as? NSNumber
        XCTAssertEqual(mode?.intValue, 0o600)

        let symDir = try tempDir(self)
        let symStore = BankStore(directory: symDir)
        let target = symDir.appendingPathComponent("victim.txt")
        try Data("keep\n".utf8).write(to: target)
        try FileManager.default.createSymbolicLink(at: symDir.appendingPathComponent("submit-reports.jsonl"), withDestinationURL: target)
        XCTAssertThrowsError(try symStore.logSubmitReport(report: report, meta: meta, source: .chrome))
        XCTAssertEqual(try Data(contentsOf: target), Data("keep\n".utf8))

        let concStore = BankStore(directory: try tempDir(self))
        let lock = NSLock()
        var failed = 0
        DispatchQueue.concurrentPerform(iterations: 2) { w in
            for _ in 0..<100 {
                do { try concStore.logSubmitReport(report: report, meta: meta, source: w == 0 ? .chrome : .safari, maxBytes: 32 * 1024) }
                catch { lock.lock(); failed += 1; lock.unlock() }
            }
        }
        XCTAssertEqual(failed, 0)
    }
}

private extension ISO8601DateFormatter {
    static var submitFractional: ISO8601DateFormatter {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f
    }
}
