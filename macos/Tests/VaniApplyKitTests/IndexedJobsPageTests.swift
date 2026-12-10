import Foundation
import XCTest
@testable import VaniApplyKit

/// `IndexedJobsPage`: precomputed list/detail/scatter indices built off the main actor, and
/// `IndexedJobsPage.patched(with:minRelevance:)`: incremental patching that must match a full
/// rebuild of `JobsPage.patched(with:minRelevance:)` on every field.
final class IndexedJobsPageTests: XCTestCase {
    private func job(_ key: String, company: String = "Acme", title: String = "Engineer",
                     status: String = "digested", mark: JobMark? = nil, note: String? = nil,
                     relevance: Double? = 60, ageDays: Int? = 5,
                     dupCandidateOf: String? = nil) -> Job {
        var j = Job(key: key, company: company, title: title, status: status)
        j.mark = mark
        j.note = note
        j.relevance = relevance
        j.ageDays = ageDays
        j.dupCandidateOf = dupCandidateOf
        return j
    }

    private func page(_ view: JobView, _ jobs: [Job], counts: [String: Int], total: Int? = nil,
                      query: String? = nil, sort: String? = nil) -> JobsPage {
        var p = JobsPage(view: view.rawValue, jobs: jobs, total: total ?? jobs.count, shown: jobs.count, counts: counts)
        p.query = query
        p.sort = sort
        return p
    }

    private func assertMatchesRebuild(_ actual: IndexedJobsPage, file: StaticString = #filePath, line: UInt = #line) {
        let rebuilt = IndexedJobsPage(actual.page)
        XCTAssertEqual(actual.page, rebuilt.page, file: file, line: line)
        XCTAssertEqual(actual.byKey, rebuilt.byKey, file: file, line: line)
        XCTAssertEqual(actual.keys, rebuilt.keys, file: file, line: line)
        XCTAssertEqual(actual.withoutPossibleDuplicates, rebuilt.withoutPossibleDuplicates, file: file, line: line)
        XCTAssertEqual(actual.withoutPossibleDuplicatesKeys, rebuilt.withoutPossibleDuplicatesKeys, file: file, line: line)
        XCTAssertEqual(actual.scatterPoints, rebuilt.scatterPoints, file: file, line: line)
        XCTAssertEqual(actual.postingGroups, rebuilt.postingGroups, file: file, line: line)
        for j in actual.page.jobs {
            XCTAssertEqual(actual.postingGroups.others(of: j.key), rebuilt.postingGroups.others(of: j.key),
                           "others(of: \(j.key))", file: file, line: line)
        }
    }

    // MARK: Construction equivalence

    func testSnapshotMatchesBaselineHelpersOnEveryField() {
        let rows = [
            job("k:1", company: "Acme", title: "Systems Engineer", relevance: 82, ageDays: 2),
            job("k:2", company: "  ACME ", title: "systems   engineer", relevance: 75, ageDays: 10, dupCandidateOf: "k:1"),
            job("k:3", company: "Beta", title: "Staff Engineer", relevance: nil, ageDays: 4),
            job("k:4", company: "Gamma", title: "ML Engineer", relevance: 55, ageDays: nil),
            job("k:5", company: "Delta", title: "Infra Engineer", relevance: 40, ageDays: 1, dupCandidateOf: "k:missing"),
        ]
        let p = page(.new, rows, counts: ["new": 5, "all": 5])
        let snap = IndexedJobsPage(p)

        XCTAssertEqual(snap.page, p)
        XCTAssertEqual(snap.keys, rows.map(\.key))
        XCTAssertEqual(snap.byKey.count, rows.count)
        for r in rows {
            XCTAssertEqual(snap.byKey[r.key], r)
        }

        // Duplicate hiding matches Job.hidingPossibleDuplicates exactly: any row with a non-empty
        // dupCandidateOf (k:2 and k:5) is excluded.
        let expectedVisible = Job.hidingPossibleDuplicates(rows)
        XCTAssertEqual(expectedVisible.map(\.key), ["k:1", "k:3", "k:4"])
        XCTAssertEqual(snap.withoutPossibleDuplicates, expectedVisible)
        XCTAssertEqual(snap.withoutPossibleDuplicatesKeys, expectedVisible.map(\.key))
        XCTAssertEqual(snap.visibleJobs(hidingDuplicates: false), rows)
        XCTAssertEqual(snap.visibleJobs(hidingDuplicates: true), expectedVisible)
        XCTAssertEqual(snap.visibleKeys(hidingDuplicates: false), rows.map(\.key))
        XCTAssertEqual(snap.visibleKeys(hidingDuplicates: true), expectedVisible.map(\.key))

        // Scatter points require both ageDays and relevance.
        XCTAssertEqual(snap.scatterPoints.map(\.key), ["k:1", "k:2", "k:5"])

        // PostingGroups matches direct construction.
        let directGroups = PostingGroups(rows)
        XCTAssertEqual(snap.postingGroups, directGroups)
        XCTAssertEqual(snap.postingGroups.others(of: "k:1").map(\.key), ["k:2"])
        XCTAssertEqual(snap.postingGroups.others(of: "k:2").map(\.key), ["k:1"])
        XCTAssertEqual(snap.postingGroups.others(of: "k:3"), [])
    }

    // MARK: Incremental patching equivalence

    func testInPlaceWritePatchMatchesFullRebuild() throws {
        let rows = [
            job("k:1", company: "Acme", title: "Dev", mark: .saved, note: "old", relevance: 80, ageDays: 3),
            job("k:2", company: "ACME", title: "dev", mark: .saved, relevance: 70, ageDays: 5, dupCandidateOf: "k:1"),
            job("k:3", company: "Beta", title: "PM", mark: .saved, relevance: nil, ageDays: 1),
        ]
        let snap = IndexedJobsPage(page(.saved, rows, counts: ["saved": 3, "all": 3]))
        var reply = job("k:1", company: "Acme", title: "Dev", mark: .saved, note: "updated note", relevance: 80, ageDays: 3)
        reply.stage = .interview

        let patched = try XCTUnwrap(snap.patched(with: reply, minRelevance: nil))
        assertMatchesRebuild(patched)
        XCTAssertEqual(patched.byKey["k:1"]?.note, "updated note")
        XCTAssertEqual(patched.byKey["k:1"]?.stage, .interview)
        XCTAssertEqual(patched.postingGroups.others(of: "k:2").first?.note, "updated note")
        XCTAssertEqual(patched.scatterPoints.first(where: { $0.key == "k:1" })?.note, "updated note")
        XCTAssertEqual(patched.withoutPossibleDuplicates.first(where: { $0.key == "k:1" })?.note, "updated note")
    }

    func testRemovingRowFromSingletonTwoAndThreeMemberGroupsMatchesFullRebuild() throws {
        let rows = [
            // Singleton
            job("s:1", company: "Solo", title: "Eng", relevance: 70, ageDays: 1),
            // 2-member group (with a possible duplicate pointing to p:1)
            job("p:1", company: "Pair", title: "Eng", relevance: 80, ageDays: 2),
            job("p:2", company: "pair", title: "eng", relevance: 75, ageDays: 3, dupCandidateOf: "p:1"),
            // 3-member group
            job("t:1", company: "Trio", title: "Eng", relevance: 65, ageDays: 4),
            job("t:2", company: "Trio", title: "Eng", relevance: 60, ageDays: 5),
            job("t:3", company: "Trio", title: "Eng", relevance: 55, ageDays: 6),
        ]
        var snap = IndexedJobsPage(page(.new, rows, counts: ["new": 6, "all": 6]))

        // Remove singleton.
        snap = try XCTUnwrap(snap.patched(with: job("s:1", company: "Solo", title: "Eng", mark: .hidden), minRelevance: nil))
        assertMatchesRebuild(snap)
        XCTAssertNil(snap.byKey["s:1"])
        XCTAssertEqual(snap.postingGroups.others(of: "s:1"), [])

        // Remove leader of 2-member group: p:2 still has dupCandidateOf so it remains hidden from
        // withoutPossibleDuplicates, and it no longer has a sibling in postingGroups.
        snap = try XCTUnwrap(snap.patched(with: job("p:1", company: "Pair", title: "Eng", mark: .saved), minRelevance: nil))
        assertMatchesRebuild(snap)
        XCTAssertFalse(snap.withoutPossibleDuplicatesKeys.contains("p:2"))
        XCTAssertEqual(snap.postingGroups.others(of: "p:2"), [])

        // Remove leader of 3-member group when another group sits between members:
        // verifies first-appearance order of groups matches a fresh rebuild.
        let interleaved = [
            job("a:1", company: "Alpha", title: "Eng"),
            job("b:1", company: "Beta", title: "PM"),
            job("a:2", company: "Alpha", title: "Eng"),
        ]
        var interleavedSnap = IndexedJobsPage(page(.new, interleaved, counts: ["new": 3, "all": 3]))
        interleavedSnap = try XCTUnwrap(interleavedSnap.patched(
            with: job("a:1", company: "Alpha", title: "Eng", mark: .hidden), minRelevance: nil
        ))
        assertMatchesRebuild(interleavedSnap)
        XCTAssertEqual(interleavedSnap.postingGroups.groups, [["b:1"], ["a:2"]])

        // Remove middle member of 3-member group: t:1 and t:3 remain siblings.
        snap = try XCTUnwrap(snap.patched(with: job("t:2", company: "Trio", title: "Eng", mark: .applied), minRelevance: nil))
        assertMatchesRebuild(snap)
        XCTAssertEqual(snap.postingGroups.others(of: "t:1").map(\.key), ["t:3"])
        XCTAssertEqual(snap.postingGroups.others(of: "t:3").map(\.key), ["t:1"])
    }

    func testPatchReturnsNilWhenPagePatchReturnsNil() {
        let snap = IndexedJobsPage(page(.saved, [job("k:1", mark: .saved)], counts: ["saved": 1, "all": 1]))
        XCTAssertNil(snap.patched(with: job("k:missing", mark: .saved), minRelevance: nil))
    }

    func testDuplicateKeysInInputPatchMatchesFullRebuild() throws {
        let rows = [
            job("k:1", company: "Acme", title: "Dev", mark: .saved, note: "a"),
            job("k:1", company: "Acme", title: "Dev", mark: .saved, note: "b"),
            job("k:2", company: "Acme", title: "Dev", mark: .saved, note: "c"),
        ]
        let snap = IndexedJobsPage(page(.saved, rows, counts: ["saved": 3, "all": 3]))
        let updated = try XCTUnwrap(snap.patched(with: job("k:1", company: "Acme", title: "Dev", mark: .saved, note: "new"),
                                                 minRelevance: nil))
        assertMatchesRebuild(updated)
    }

    // MARK: Scaling benchmarks

    func testIndexedJobsPageBuildAndPatchAt1000Rows() throws {
        let rows = (0..<1_000).map { i in
            job("k:\(i)", company: "Company \(i % 100)", title: "Role \(i % 5)",
                relevance: Double(i % 100), ageDays: i % 30,
                dupCandidateOf: i % 10 == 1 ? "k:\(i - 1)" : nil)
        }
        let p = page(.all, rows, counts: ["new": 1_000, "all": 1_000])
        let reply = job("k:500", company: "Company 0", title: "Role 0", mark: .saved, note: "ping",
                        relevance: 0, ageDays: 20)
        measure {
            let snap = IndexedJobsPage(p)
            let patched = snap.patched(with: reply, minRelevance: nil)
            XCTAssertEqual(patched?.byKey["k:500"]?.note, "ping")
        }
    }

    func testIndexedJobsPageBuildAndPatchAt5000Rows() throws {
        let rows = (0..<5_000).map { i in
            job("k:\(i)", company: "Company \(i % 250)", title: "Role \(i % 7)",
                relevance: Double(i % 100), ageDays: i % 30,
                dupCandidateOf: i % 10 == 1 ? "k:\(i - 1)" : nil)
        }
        let p = page(.all, rows, counts: ["new": 5_000, "all": 5_000])
        let reply = job("k:2500", company: "Company 0", title: "Role 1", mark: .saved, note: "ping",
                        relevance: 0, ageDays: 10)
        measure {
            let snap = IndexedJobsPage(p)
            let patched = snap.patched(with: reply, minRelevance: nil)
            XCTAssertEqual(patched?.byKey["k:2500"]?.note, "ping")
        }
    }
}
