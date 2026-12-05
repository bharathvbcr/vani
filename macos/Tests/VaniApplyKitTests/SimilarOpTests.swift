import Foundation
import XCTest
@testable import VaniApplyKit

/// The `similar` native op (SimilarOp in SimilarLabels.swift): what the page may ask, what vani's reply must be before
/// the page sees it, and the process it runs, with a shell script standing in for vani (no model needed).
final class SimilarOpTests: XCTestCase {
    private func req(_ texts: Any = ["a question", "a saved wording"], split: Any = 1, priv: Any = false, minCos: Any = 0.5) -> [String: Any] {
        ["op": "similar", "texts": texts, "split": split, "private": priv, "min_cos": minCos]
    }

    func testTheRequestIsBoundedAndTyped() {
        XCTAssertEqual(SimilarOp.request(req()), SimilarOp.Request(texts: ["a question", "a saved wording"], split: 1, isPrivate: false, minCos: 0.5))
        let long = String(repeating: "x", count: SimilarOp.maxTextScalars)
        XCTAssertNotNil(SimilarOp.request(req([long, "b"])))
        let bad: [[String: Any]] = [
            req(["only one"]),
            req([String]()),
            req(Array(repeating: "t", count: SimilarOp.maxTexts + 1), split: 1),
            req(["a", ""]),
            req(["a", "   "]),
            req(["a", long + "x"]),
            req(["a", 7]),
            req("not a list"),
            req(split: 0), req(split: 2), req(split: -1), req(split: 1.5), req(split: true), req(split: "1"),
            req(priv: "yes"), req(priv: 1),
            req(minCos: -0.1), req(minCos: 1.1), req(minCos: Double.nan), req(minCos: "0.5"), req(minCos: true),
            ["op": "similar", "texts": ["a", "b"], "split": 1, "private": false],
            ["op": "similar", "texts": ["a", "b"], "split": 1, "min_cos": 0.5],
        ]
        for (i, r) in bad.enumerated() { XCTAssertNil(SimilarOp.request(r), "case \(i)") }
        // A text padded past four bytes a character is refused before it is read further.
        XCTAssertNil(SimilarOp.request(req(["a", String(repeating: "é", count: 10) + String(repeating: " ", count: 4 * SimilarOp.maxTextScalars)])))
    }

    private let r3 = SimilarOp.Request(texts: ["value", "option one", "option two"], split: 1, isPrivate: true, minCos: 0)

    private func pair(_ a: Any, _ b: Any, _ cos: Any = 0.9, _ tier: Any = "possible") -> [String: Any] {
        ["a": a, "b": b, "cos": cos, "tier": tier]
    }

    func testAReplyIsTrustedOnlyWhenEveryPairCrossesTheSplitAndPrivacyIsConfirmed() {
        let good: [String: Any] = ["available": true, "split": 1, "private": true, "pairs": [pair(0, 1), pair(0, 2, 0.97, "likely")]]
        let ok = SimilarOp.checked(good, for: r3)
        XCTAssertEqual(ok["available"] as? Bool, true)
        XCTAssertEqual((ok["pairs"] as? [[String: Any]])?.count, 2)
        // The closed reply passes its own check again (the agent relays it to Safari's client).
        XCTAssertEqual(SimilarOp.checked(ok, for: r3)["available"] as? Bool, true)

        let refused: [[String: Any]] = [
            ["split": 1, "private": true, "pairs": []],                                   // no availability
            ["available": "true", "split": 1, "private": true, "pairs": []],
            ["available": true, "private": true, "pairs": []],                            // an old vani: no split echoed
            ["available": true, "split": 1, "pairs": []],                                  // privacy not confirmed
            ["available": true, "split": 1, "private": false, "pairs": []],
            ["available": true, "split": 2, "private": true, "pairs": []],
            ["available": true, "split": 1, "private": true],                               // no pairs
            ["available": true, "split": 1, "private": true, "pairs": [pair(1, 2)]],        // within the second side
            ["available": true, "split": 1, "private": true, "pairs": [pair(0, 3)]],        // a text not sent
            ["available": true, "split": 1, "private": true, "pairs": [pair(-1, 1)]],
            ["available": true, "split": 1, "private": true, "pairs": [pair(0, 1, 1.5)]],
            ["available": true, "split": 1, "private": true, "pairs": [pair(0, 1, "0.9")]],
            ["available": true, "split": 1, "private": true, "pairs": [pair(0, 1, 0.9, "same")]],
            ["available": true, "split": 1, "private": true, "pairs": [pair(0.5, 1)]],
            ["available": true, "split": 1, "private": true, "pairs": [pair(true, 1)]],
            ["available": true, "split": 1, "private": true, "pairs": ["not a pair"]],
            ["available": true, "split": 1, "private": true,
             "pairs": Array(repeating: pair(0, 1), count: SimilarOp.maxPairs + 1)],
        ]
        for (i, o) in refused.enumerated() {
            let r = SimilarOp.checked(o, for: r3)
            XCTAssertEqual(r["available"] as? Bool, false, "case \(i)")
            XCTAssertNil(r["pairs"], "case \(i): a refused reply carries no partial list")
            XCTAssertFalse((r["reason"] as? String ?? "").isEmpty, "case \(i)")
        }
        // vani's own "did not run" passes through with its reason, cut to 200 characters.
        let down = SimilarOp.checked(["available": false, "reason": String(repeating: "r", count: 500), "pairs": []], for: r3)
        XCTAssertEqual(down["available"] as? Bool, false)
        XCTAssertEqual((down["reason"] as? String)?.count, 200)
        XCTAssertEqual(SimilarOp.checked(["available": false, "pairs": []], for: r3)["reason"] as? String, "vani reported no reason")
    }

    // MARK: the process

    /// Bytes a real `-tags tessl` vani printed on 2026-12-03 (no pairs at 0.95; identical texts, which Go clamps to
    /// exactly 1): both must pass `checked`, or a page with no near wording would read as "the check did not run".
    func testRealVaniRepliesPassTheCheck() throws {
        let none = #"{"available":true,"model":"tessl/embeddinggemma-2@914f7f89142e33e77833254d9c9b90c3cef7303b/f32/d768","pairs":[],"split":1,"private":true}"#
        let one = #"{"available":true,"model":"tessl/embeddinggemma-2@914f7f89142e33e77833254d9c9b90c3cef7303b/f32/d768","pairs":[{"a":0,"b":1,"cos":1,"tier":"likely"},{"a":0,"b":2,"cos":0.808408386940501,"tier":"possible"}],"split":1,"private":true}"#
        let r0 = SimilarOp.Request(texts: ["Zebra crossing", "Quarterly tax filing"], split: 1, isPrivate: true, minCos: 0.95)
        let r1 = SimilarOp.Request(texts: ["None", "None", "Secret"], split: 1, isPrivate: true, minCos: 0)
        let o0 = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(none.utf8)) as? [String: Any])
        let o1 = try XCTUnwrap(try JSONSerialization.jsonObject(with: Data(one.utf8)) as? [String: Any])
        let c0 = SimilarOp.checked(o0, for: r0)
        XCTAssertEqual(c0["available"] as? Bool, true, "\(c0)")
        XCTAssertEqual((c0["pairs"] as? [Any])?.count, 0)
        let c1 = SimilarOp.checked(o1, for: r1)
        XCTAssertEqual(c1["available"] as? Bool, true, "\(c1)")
        XCTAssertEqual((c1["pairs"] as? [[String: Any]])?.first?["cos"] as? Double, 1)
    }

    private func fakeVani(_ body: String) throws -> (vani: URL, args: URL, stdin: URL) {
        let dir = try tempDir(self)
        let vani = dir.appendingPathComponent("vani"), args = dir.appendingPathComponent("args"), stdin = dir.appendingPathComponent("stdin.json")
        try Data("#!/bin/sh\necho \"$@\" > '\(args.path)'\ncat > '\(stdin.path)'\n\(body)\n".utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: vani.path)
        return (vani, args, stdin)
    }

    func testSimilarRunsVaniWithTheRequestOnStdinAndADeadline() throws {
        let f = try fakeVani(#"echo '{"available":true,"model":"m","split":1,"private":true,"pairs":[{"a":0,"b":1,"cos":0.93,"tier":"possible"}]}'"#)
        let r = SimilarLabels(vaniBinary: f.vani, configPath: "/tmp/c.json", stateDir: "/tmp/state").similar(r3)
        XCTAssertEqual(r["available"] as? Bool, true)
        let args = try String(contentsOf: f.args, encoding: .utf8)
        XCTAssertEqual(args.trimmingCharacters(in: .whitespacesAndNewlines), "answers similar --json --timeout \(SimilarOp.vaniSeconds)s")
        let sent = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(contentsOf: f.stdin)) as? [String: Any])
        XCTAssertEqual(sent["texts"] as? [String], r3.texts)
        XCTAssertEqual(sent["private"] as? Bool, true)
        XCTAssertEqual(sent["split"] as? Int, 1)
        XCTAssertEqual(sent["min_cos"] as? Double, 0)
    }

    func testAVaniThatFailsIsTheCheckNotRunningNeverNoPairs() throws {
        let cases = [
            #"echo '{"error":"answers similar: request is not ...","code":"runtime"}'; exit 1"#,
            "exit 2",
            "echo 'not json'",
            #"echo '{"available":true,"pairs":[]}'"#, // an old vani that ignored split and private
        ]
        for body in cases {
            let f = try fakeVani(body)
            let r = SimilarLabels(vaniBinary: f.vani).similar(r3)
            XCTAssertEqual(r["available"] as? Bool, false, body)
            XCTAssertNil(r["pairs"], body)
        }
        let missing = SimilarLabels(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani")).similar(r3)
        XCTAssertEqual(missing["available"] as? Bool, false)
    }

    func testAHungVaniIsStoppedAtTheDeadline() throws {
        let f = try fakeVani("sleep 30")
        let started = Date()
        let r = SimilarLabels(vaniBinary: f.vani, timeout: 1).similar(r3)
        XCTAssertEqual(r["available"] as? Bool, false)
        XCTAssertLessThan(Date().timeIntervalSince(started), 5)
    }

    // MARK: the op

    struct Recording: SimilarBackend, @unchecked Sendable {
        let seen = NSMutableArray()
        func similar(_ request: SimilarOp.Request) -> [String: Any] {
            seen.add(request.texts)
            return ["available": true, "split": request.split, "private": request.isPrivate, "pairs": []]
        }
    }

    func testTheOpChecksTheRequestAndHasAnAnswerWithoutABackend() throws {
        let store = BankStore(directory: try tempDir(self))
        let backend = Recording()
        let ok = NativeProtocol.handle(req(), store: store, source: .chrome, similar: backend)
        XCTAssertEqual(ok["available"] as? Bool, true)
        XCTAssertEqual(backend.seen.count, 1)
        let bad = NativeProtocol.handle(req(["one"]), store: store, source: .chrome, similar: backend)
        XCTAssertEqual(bad["code"] as? String, "bad_request")
        XCTAssertEqual(backend.seen.count, 1, "a bad request never reaches the backend")
        // No backend and no agent: unavailable, never "no pairs".
        let none = NativeProtocol.handle(req(), store: store, source: .safari)
        XCTAssertEqual(none["available"] as? Bool, false)
        XCTAssertNil(none["pairs"])
        // The retired on-device op is an unknown op now.
        let old = NativeProtocol.handle(["op": "sameQuestion", "a": "x", "b": "y"], store: store, source: .chrome)
        XCTAssertNotNil(old["error"])
    }

    func testUnreadableSettingsRefuseEveryRequest() throws {
        let dir = try tempDir(self)
        try Data("{not json".utf8).write(to: dir.appendingPathComponent("draft-settings.json"))
        let r = DraftSettings.similar(loadingFrom: dir, vaniBinary: URL(fileURLWithPath: "/nonexistent/vani")).similar(r3)
        XCTAssertEqual(r["available"] as? Bool, false)
        XCTAssertTrue((r["reason"] as? String ?? "").contains("settings"))
    }

    func testAnAgentThatIsNotRunningIsUnavailable() {
        let client = XPCAgentClient(serviceName: "\(AppGroup.identifier).no-such-service-\(UUID().uuidString)")
        let r = client.similar(r3)
        XCTAssertEqual(r["available"] as? Bool, false)
        XCTAssertNil(r["pairs"])
    }
    // MARK: native timing (the fill report's ms.similar)

    /// The op's reply says how long the vani call took in this process and what answered it, so the extension can tell
    /// the call's own time from the hops before it. A check that did not run is timed too.
    func testTheReplyCarriesTheVaniCallsOwnTime() throws {
        let f = try fakeVani("sleep 0.3\n" + #"echo '{"available":true,"model":"m","split":1,"private":true,"pairs":[]}'"#)
        let r = SimilarLabels(vaniBinary: f.vani).similar(r3)
        XCTAssertEqual(r["available"] as? Bool, true)
        let t = try XCTUnwrap(r["timing"] as? [String: Any], "\(r)")
        XCTAssertEqual(t["via"] as? String, "oneshot")
        XCTAssertNil(t["warm"], "a one-shot always loads the model: no warm flag")
        let ms = try XCTUnwrap(t["ms"] as? Int)
        XCTAssertGreaterThanOrEqual(ms, 250)
        XCTAssertLessThan(ms, Int(SimilarOp.processSeconds * 1000) + 2000)
        let down = SimilarLabels(vaniBinary: try fakeVani("exit 2").vani).similar(r3)
        XCTAssertEqual(down["available"] as? Bool, false)
        XCTAssertEqual((down["timing"] as? [String: Any])?["via"] as? String, "oneshot")
    }

    /// Safari's client relays the agent's reply through the same check; a well-formed timing goes with it, anything
    /// else is dropped (the reply itself is unchanged by a bad timing).
    func testTheRelayKeepsOnlyAWellFormedTiming() {
        let reply: [String: Any] = ["available": true, "split": 1, "private": true, "pairs": [pair(0, 1)]]
        for good: [String: Any] in [["ms": 960, "via": "oneshot"], ["ms": 95, "via": "resident", "warm": true],
                                    ["ms": 0, "via": "resident", "warm": false], ["ms": 1890, "via": "fallback"]] {
            var o = reply
            o["timing"] = good
            let r = SimilarOp.relayed(o, for: r3)
            XCTAssertEqual(r["available"] as? Bool, true)
            XCTAssertEqual(SimilarOp.Timing(r["timing"]), SimilarOp.Timing(good), "\(good)")
        }
        let bad: [Any] = [7, "960", [String: Any](), ["ms": -1, "via": "oneshot"], ["ms": 1.5, "via": "oneshot"],
                          ["ms": "9", "via": "oneshot"], ["ms": 600_001, "via": "oneshot"], ["ms": 9, "via": "cache"],
                          ["ms": 9, "via": "resident"], ["ms": 9, "via": "resident", "warm": 1], ["ms": 9, "via": "oneshot", "warm": true],
                          ["ms": true, "via": "oneshot"], ["ms": 9, "via": "oneshot", "extra": 1]]
        for (i, t) in bad.enumerated() {
            var o = reply
            o["timing"] = t
            let r = SimilarOp.relayed(o, for: r3)
            XCTAssertEqual(r["available"] as? Bool, true, "case \(i)")
            XCTAssertNil(r["timing"], "case \(i): \(t)")
        }
        // A refused reply keeps its timing: the call still took that long.
        let refused = SimilarOp.relayed(["available": true, "pairs": [], "timing": ["ms": 12, "via": "oneshot"]], for: r3)
        XCTAssertEqual(refused["available"] as? Bool, false)
        XCTAssertEqual((refused["timing"] as? [String: Any])?["ms"] as? Int, 12)
    }
}
