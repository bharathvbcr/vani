import Foundation
import SQLite3
import XCTest
@testable import VaniApplyKit

/// The SQLite mirror patched with row deltas must hold exactly what a full resync of the same
/// snapshot writes, table by table, whatever sequence of writes reached it.
final class BankMirrorDeltaTests: XCTestCase {
    /// SplitMix64: a seeded generator, so a failure names the seed that reproduces it.
    private struct SeededRNG: RandomNumberGenerator {
        var state: UInt64
        mutating func next() -> UInt64 {
            state &+= 0x9E37_79B9_7F4A_7C15
            var z = state
            z = (z ^ (z >> 30)) &* 0xBF58_476D_1CE4_E5B9
            z = (z ^ (z >> 27)) &* 0x94D0_49BB_1331_11EB
            return z ^ (z >> 31)
        }
    }

    /// Every row of every mirror table as text, sorted: the whole mirror, rowids aside.
    private func dump(_ databaseURL: URL) throws -> [String: [String]] {
        var db: OpaquePointer?
        guard sqlite3_open_v2(databaseURL.path, &db, SQLITE_OPEN_READONLY, nil) == SQLITE_OK else {
            throw NSError(domain: "dump", code: 1)
        }
        defer { sqlite3_close(db) }
        var out: [String: [String]] = [:]
        for table in ["meta", "settings", "answers", "labels", "signatures"] {
            var stmt: OpaquePointer?
            guard sqlite3_prepare_v2(db, "SELECT * FROM \(table);", -1, &stmt, nil) == SQLITE_OK else {
                throw NSError(domain: "dump", code: 2)
            }
            defer { sqlite3_finalize(stmt) }
            var rows: [String] = []
            while sqlite3_step(stmt) == SQLITE_ROW {
                var cols: [String] = []
                for i in 0..<sqlite3_column_count(stmt) {
                    cols.append(sqlite3_column_text(stmt, i).map { String(cString: $0) } ?? "<null>")
                }
                rows.append(cols.joined(separator: "\u{1F}"))
            }
            out[table] = rows.sorted()
        }
        return out
    }

    /// The mirror a resync of snapshot writes into a fresh directory.
    private func resynced(_ snapshot: Snapshot) throws -> [String: [String]] {
        let sqlite = try SQLiteBankStore(directory: try tempDir(self))
        try sqlite.resync(snapshot)
        return try dump(sqlite.databaseURL)
    }

    private static let keys = (0..<12).map { "question \($0)" }
    private static let labelWords = ["city", "start date", "team size", "role title", "notice period", "pronoun"]

    private func randomAnswer(_ key: String, _ rng: inout SeededRNG) -> Answer {
        let labels = Array(Self.labelWords.shuffled(using: &rng).prefix(Int.random(in: 0...3, using: &rng)))
        let sigs = (0..<Int.random(in: 0...2, using: &rng)).map { "gh:\(key.count):\($0)" }
        let kinds: [FieldKind] = [.text, .text, .select]
        return Answer(key: key, labels: [key] + labels, kind: kinds.randomElement(using: &rng)!,
                      value: ["v\(Int.random(in: 0...3, using: &rng))"], sensitivity: .standard, signatures: sigs,
                      uses: Int.random(in: 0...3, using: &rng), fills: Int.random(in: 0...3, using: &rng),
                      updatedAt: "2026-10-1\(Int.random(in: 0...9, using: &rng))T00:00:00.000Z",
                      review: Bool.random(using: &rng))
    }

    private static let secret = Answer(key: "passport number", labels: ["passport number"], kind: .text,
                                       value: ["X0000000"], sensitivity: .standard, signatures: [], uses: 1, fills: 0,
                                       updatedAt: "2026-10-18T00:00:00.000Z", review: false)

    /// Random puts, updates and patches (new, changed, unchanged and deleted rows, label and
    /// signature churn, settings changes, a secret row, deletes of absent keys, a key both deleted
    /// and upserted, repeated keys in one patch), with the mirror also knocked off its revision now
    /// and then: after every write the delta-patched mirror equals a resync of what bank.json holds.
    func testDeltaMirrorMatchesResyncOverRandomWrites() throws {
        for seed in UInt64(1)...UInt64(12) {
            var rng = SeededRNG(state: seed)
            let dir = try tempDir(self)
            let store = BankStore(directory: dir)
            let sqlite = try XCTUnwrap(store.sqlite)
            for step in 0..<25 {
                let current = try store.read()
                switch Int.random(in: 0..<4, using: &rng) {
                case 0:
                    var bank = current.bank
                    for _ in 0..<Int.random(in: 0...4, using: &rng) {
                        let k = Self.keys.randomElement(using: &rng)!
                        if Bool.random(using: &rng) { bank.answers[k] = randomAnswer(k, &rng) } else { bank.answers[k] = nil }
                    }
                    if Int.random(in: 0..<4, using: &rng) == 0 { bank.answers[Self.secret.key] = Self.secret }
                    if Int.random(in: 0..<3, using: &rng) == 0 { bank.settings.captureSelfId.toggle() }
                    guard case .stored = try store.put(baseRev: current.rev, bank: bank) else {
                        return XCTFail("seed \(seed) step \(step): put conflicted")
                    }
                case 1:
                    try store.update { bank in
                        if let k = bank.answers.keys.sorted().first { bank.answers[k]?.value = ["edited \(step)"] }
                        if Bool.random(using: &rng) {
                            bank.settings.disabledHosts = Bool.random(using: &rng) ? ["skip.example"] : []
                        }
                    }
                case 2:
                    var upsert: [Answer] = []
                    for _ in 0..<Int.random(in: 0...3, using: &rng) {
                        upsert.append(randomAnswer(Self.keys.randomElement(using: &rng)!, &rng))
                    }
                    if let first = upsert.first, Bool.random(using: &rng) { upsert.append(first) }
                    if Int.random(in: 0..<4, using: &rng) == 0 { upsert.append(Self.secret) }
                    let deletes = (0..<Int.random(in: 0...2, using: &rng)).map { _ in Self.keys.randomElement(using: &rng)! }
                        + (Bool.random(using: &rng) ? ["never stored"] : [])
                    _ = try store.patch(upsert: upsert, deleteKeys: deletes + upsert.prefix(1).map(\.key), baseRev: current.rev)
                default:
                    // Knock the mirror off: another writer moved its revision, or its file went away.
                    if Bool.random(using: &rng) {
                        _ = try sqlite.patch(upsert: [answer("stray row", "drift")], deleteKeys: [])
                    } else {
                        for suffix in ["", "-wal", "-shm"] {
                            try? FileManager.default.removeItem(atPath: sqlite.databaseURL.path + suffix)
                        }
                    }
                    try store.update { $0.answers["question 0"] = self.randomAnswer("question 0", &rng) }
                }
                let snap = try store.read()
                XCTAssertEqual(try dump(sqlite.databaseURL), try resynced(snap), "seed \(seed) step \(step)")
            }
        }
    }

    /// The delta names exactly the answer rows that differ, in a fixed order.
    func testMirrorDeltaListsOnlyChanges() {
        let a = answer("a"), b = answer("b"), c = answer("c")
        var b2 = b
        b2.labels = ["b", "other"]
        let old = Bank(answers: ["a": a, "b": b, "c": c])
        var new = Bank(answers: ["a": a, "b": b2, "d": answer("d")])
        var delta = BankStore.mirrorDelta(from: old, to: new)
        XCTAssertEqual(delta.upsert.map(\.key), ["b", "d"])
        XCTAssertEqual(delta.deleteKeys, ["c"])
        new.settings.captureSelfId.toggle()
        delta = BankStore.mirrorDelta(from: old, to: new)
        XCTAssertEqual(delta.upsert.map(\.key), ["b", "d"])
        delta = BankStore.mirrorDelta(from: old, to: old)
        XCTAssertTrue(delta.upsert.isEmpty && delta.deleteKeys.isEmpty)
        delta = BankStore.mirrorDelta(from: .empty, to: .empty)
        XCTAssertTrue(delta.upsert.isEmpty && delta.deleteKeys.isEmpty)
    }

    /// Benchmark: one changed row mirrored as a delta patch against a full resync, on a bank of
    /// 500 and of Limits.maxAnswers answers, interleaved, min and median of n. It prints the numbers
    /// and asserts only that both arms leave the same mirror.
    func testBenchmarkDeltaPatchAgainstResync() throws {
        for total in [500, Limits.maxAnswers] {
            // Two mirrors of the same bank, one per arm, so neither arm runs on the other's pages;
            // the arm that goes first alternates.
            let patched = try SQLiteBankStore(directory: try tempDir(self))
            let resyncedStore = try SQLiteBankStore(directory: try tempDir(self))
            var bank = Bank()
            for i in 0..<total {
                let k = String(format: "question %04d", i)
                bank.answers[k] = Answer(key: k, labels: [k, "label \(i % 7)"], kind: .text, value: ["answer value \(i)"],
                                         sensitivity: .standard, signatures: ["gh:\(i)"], uses: 1, fills: 0,
                                         updatedAt: "2026-10-18T00:00:00.000Z", review: false)
            }
            var rev = 1
            try patched.resync(Snapshot(rev: rev, bank: bank))
            try resyncedStore.resync(Snapshot(rev: rev, bank: bank))
            let n = 15
            var patchTimes: [Double] = [], resyncTimes: [Double] = []
            for i in 0..<n {
                var next = bank
                next.answers[String(format: "question %04d", (i * 37) % total)]?.value = ["edited \(i)"]
                let delta = BankStore.mirrorDelta(from: bank, to: next)
                let patchArm = {
                    let t0 = DispatchTime.now().uptimeNanoseconds
                    let res = try patched.patch(upsert: delta.upsert, deleteKeys: delta.deleteKeys, baseRev: rev, settings: next.settings)
                    patchTimes.append(Double(DispatchTime.now().uptimeNanoseconds - t0) / 1e6)
                    XCTAssertEqual(res.rev, rev + 1)
                }
                let resyncArm = {
                    let t0 = DispatchTime.now().uptimeNanoseconds
                    try resyncedStore.resync(Snapshot(rev: rev + 1, bank: next))
                    resyncTimes.append(Double(DispatchTime.now().uptimeNanoseconds - t0) / 1e6)
                }
                if i % 2 == 0 { try patchArm(); try resyncArm() } else { try resyncArm(); try patchArm() }
                bank = next
                rev += 1
            }
            let stats = { (xs: [Double]) -> String in
                let s = xs.sorted()
                return String(format: "min %.3f ms, median %.3f ms, max %.3f ms", s[0], s[s.count / 2], s[s.count - 1])
            }
            print("bank mirror benchmark: \(total) answers, n=\(n): delta patch \(stats(patchTimes)); resync \(stats(resyncTimes))")
            XCTAssertEqual(try dump(patched.databaseURL), try dump(resyncedStore.databaseURL))
        }
    }
}
