import XCTest
@testable import VaniApplyKit

final class JobListPresentationTests: XCTestCase {
    private func job(_ key: String, _ company: String, _ title: String, age: Int? = nil) -> Job {
        var j = Job(key: key, company: company, title: title)
        j.ageDays = age
        return j
    }

    // MARK: grouping

    func testGroupsSameRoleAcrossCaseAccentsAndSpacing() {
        let jobs = [
            job("a", "Acme", "Senior Systems Engineer", age: 3),
            job("b", "Other", "Senior Systems Engineer"),
            job("c", "  ACME ", "senior   systems\tengineer", age: 40),
        ]
        let g = PostingGroups(jobs)
        XCTAssertEqual(g.groups, [["a", "c"], ["b"]], "groups keep first-appearance order")
        XCTAssertEqual(g.others(of: "a").map(\.key), ["c"])
        XCTAssertEqual(g.others(of: "c").map(\.key), ["a"])
        XCTAssertEqual(g.others(of: "b"), [])
        XCTAssertEqual(g.others(of: "nope"), [])
        XCTAssertEqual(PostingGroups([job("x", "Café", "Chef"), job("y", "Cafe", "chef")]).groups, [["x", "y"]])
    }

    func testOffPagePostingFindsSiblingsByRole() {
        let g = PostingGroups([job("b", "Acme", "Dev"), job("c", "ACME", "dev"), job("z", "Zed", "Ops")])
        let off = job("a", "Acme", "Dev")
        XCTAssertEqual(g.others(of: off).map(\.key), ["b", "c"])
        XCTAssertEqual(g.others(of: job("a", "Acme", "Other")), [])
        XCTAssertEqual(g.others(of: job("a", "", "Dev")), [])
        XCTAssertEqual(g.others(of: job("b", "Acme", "Dev")).map(\.key), ["c"], "on-page key keeps the indexed path")
    }

    func testBlankCompanyOrTitleNeverGroups() {
        let g = PostingGroups([job("a", "Acme", "   "), job("b", "Acme", ""), job("c", "", "Dev"), job("d", " ", "Dev")])
        XCTAssertEqual(g.groups, [["a"], ["b"], ["c"], ["d"]])
        XCTAssertEqual(g.others(of: "a"), [])
    }

    func testEmptyListAndDuplicateKeys() {
        XCTAssertEqual(PostingGroups([]).groups, [])
        // The same key listed twice is one posting, not its own sibling.
        let g = PostingGroups([job("a", "Acme", "Dev"), job("a", "Acme", "Dev")])
        XCTAssertEqual(g.others(of: "a"), [])
        // A duplicate key paired with distinct siblings excludes itself and preserves order.
        let g2 = PostingGroups([
            job("a", "Acme", "Dev"),
            job("b", "Acme", "Dev"),
            job("a", "Acme", "Dev"),
            job("c", "Acme", "Dev"),
        ])
        XCTAssertEqual(g2.groups, [["a", "b", "a", "c"]])
        XCTAssertEqual(g2.others(of: "a").map(\.key), ["b", "c"])
        XCTAssertEqual(g2.others(of: "b").map(\.key), ["a", "a", "c"])
        // A later singleton group with the same key does not erase an earlier multi-member group.
        let g3 = PostingGroups([
            job("a", "Acme", "Dev"),
            job("b", "Acme", "Dev"),
            job("a", "Solo", "Unique"),
        ])
        XCTAssertEqual(g3.others(of: "a").map(\.key), ["b"])
    }

    func testEmojiAndRTLNamesGroupWithoutTrapping() {
        let g = PostingGroups([job("a", "🚀 Rocket", "Dev"), job("b", "🚀 rocket", "DEV"),
                               job("c", "شركة النور", "مهندس"), job("d", "شركة  النور", "مهندس")])
        XCTAssertEqual(g.groups, [["a", "b"], ["c", "d"]])
        XCTAssertEqual(g.others(of: "a").map(\.key), ["b"])
        XCTAssertEqual(g.others(of: "c").map(\.key), ["d"])
    }

    func testLargeDuplicateGroupsBuildInLinearSpaceAndPreserveOrder() {
        // 50 groups of G = 100 postings each (5,000 total).
        let jobs = (0..<5_000).map { i in
            job("k\(i)", "Company \(i % 50)", "Role \(i % 50)", age: i % 30)
        }
        let g = PostingGroups(jobs)
        XCTAssertEqual(g.groups.count, 50)
        XCTAssertEqual(g.groups[0].count, 100)
        let others = g.others(of: "k0")
        XCTAssertEqual(others.count, 99)
        XCTAssertEqual(others.first?.key, "k50")
        XCTAssertEqual(others.last?.key, "k4950")
    }

    func testTenThousandJobsGroupQuickly() {
        let jobs = (0..<10_000).map { job("k\($0)", "Company \($0 % 500)", "Role \($0 % 7)") }
        measure {
            let g = PostingGroups(jobs)
            XCTAssertEqual(g.groups.reduce(0) { $0 + $1.count }, 10_000)
        }
    }

    func testLargeDuplicateGroupsBenchmark() {
        // 5,000 rows with large duplicate groups (G = 100 >= 50) to guard against O(G^2) regressions.
        let jobs = (0..<5_000).map { i in
            job("k\(i)", "Company \(i % 50)", "Role \(i % 50)", age: i % 60)
        }
        measure {
            let g = PostingGroups(jobs)
            XCTAssertEqual(g.groups.count, 50)
            XCTAssertEqual(g.others(of: "k0").count, 99)
        }
    }

    // MARK: JobsPageIndex

    private func richJob(_ key: String, company: String, title: String, age: Int? = nil,
                         relevance: Double? = nil, dupCandidateOf: String? = nil) -> Job {
        var j = Job(key: key, company: company, title: title)
        j.ageDays = age
        j.relevance = relevance
        j.dupCandidateOf = dupCandidateOf
        return j
    }

    func testPageIndexEmptyPage() {
        let index = JobsPageIndex([])
        XCTAssertEqual(index.postingGroups.groups, [])
        XCTAssertEqual(index.byKey, [:])
        XCTAssertEqual(index.withoutPossibleDuplicates, [])
        XCTAssertEqual(index.allKeys, [])
        XCTAssertEqual(index.withoutPossibleDuplicatesKeys, [])
        XCTAssertEqual(index.scatterPoints, [])
    }

    func testPageIndexMatchesExistingHelpers() {
        let jobs = [
            richJob("a", company: "Acme", title: "Staff Engineer", age: 2, relevance: 88),
            richJob("b", company: "  acme ", title: "staff  engineer", age: 10, relevance: 70, dupCandidateOf: "a"),
            richJob("c", company: "Beta", title: "ML Engineer", age: nil, relevance: 90),
            richJob("d", company: "Gamma", title: "Systems", age: 5, relevance: nil),
            richJob("e", company: "Delta", title: "Infra", age: 1, relevance: 65, dupCandidateOf: ""),
            richJob("a", company: "Acme Duplicate Key", title: "Other", age: 99, relevance: 10),
        ]
        let index = JobsPageIndex(jobs)
        let expectedByKey = Dictionary(jobs.map { ($0.key, $0) }, uniquingKeysWith: { first, _ in first })
        let expectedWithoutDups = Job.hidingPossibleDuplicates(jobs)
        let expectedScatter = jobs.filter { $0.ageDays != nil && $0.relevance != nil }
        let expectedGroups = PostingGroups(jobs)

        XCTAssertEqual(index.byKey, expectedByKey)
        XCTAssertEqual(index.byKey["a"]?.company, "Acme", "first occurrence wins on duplicate keys")
        XCTAssertEqual(index.withoutPossibleDuplicates, expectedWithoutDups)
        XCTAssertEqual(index.allKeys, jobs.map(\.key))
        XCTAssertEqual(index.withoutPossibleDuplicatesKeys, expectedWithoutDups.map(\.key))
        XCTAssertEqual(index.scatterPoints, expectedScatter)
        XCTAssertEqual(index.postingGroups, expectedGroups)
        XCTAssertEqual(index.postingGroups.others(of: "a").map(\.key), ["b"])
    }

    func testPageIndexMatchesHelpersAtFiveThousandRows() {
        let jobs = (0..<5_000).map { i in
            richJob(
                "k\(i)",
                company: "Company \(i % 80)",
                title: "Role \(i % 80)",
                age: i % 5 == 0 ? nil : (i % 365),
                relevance: i % 7 == 0 ? nil : Double(i % 101),
                dupCandidateOf: i % 4 == 0 ? "k0" : nil
            )
        }
        let index = JobsPageIndex(jobs)
        let expectedWithoutDups = Job.hidingPossibleDuplicates(jobs)
        let expectedScatter = jobs.filter { $0.ageDays != nil && $0.relevance != nil }
        let expectedGroups = PostingGroups(jobs)

        XCTAssertEqual(index.byKey.count, 5_000)
        XCTAssertEqual(index.allKeys.count, 5_000)
        XCTAssertEqual(index.withoutPossibleDuplicates, expectedWithoutDups)
        XCTAssertEqual(index.withoutPossibleDuplicatesKeys, expectedWithoutDups.map(\.key))
        XCTAssertEqual(index.scatterPoints, expectedScatter)
        XCTAssertEqual(index.postingGroups, expectedGroups)
    }

    func testPageIndexOneThousandRowBuildAndLookupBenchmark() {
        let jobs = (0..<1_000).map { i in
            richJob(
                "k\(i)",
                company: "Company \(i % 20)",
                title: "Role \(i % 20)",
                age: i % 120,
                relevance: Double(i % 101),
                dupCandidateOf: i % 5 == 0 ? "k0" : nil
            )
        }
        measure {
            let index = JobsPageIndex(jobs)
            var found = 0
            for i in stride(from: 0, to: 1_000, by: 10) {
                if index.byKey["k\(i)"] != nil { found += 1 }
                found += index.postingGroups.others(of: "k\(i)").isEmpty ? 0 : 1
            }
            XCTAssertGreaterThan(found, 0)
        }
    }

    func testPageIndexFiveThousandRowBuildAndLookupBenchmark() {
        let jobs = (0..<5_000).map { i in
            richJob(
                "k\(i)",
                company: "Company \(i % 50)",
                title: "Role \(i % 50)",
                age: i % 365,
                relevance: Double(i % 101),
                dupCandidateOf: i % 5 == 0 ? "k0" : nil
            )
        }
        measure {
            let index = JobsPageIndex(jobs)
            var found = 0
            for i in stride(from: 0, to: 5_000, by: 25) {
                if index.byKey["k\(i)"] != nil { found += 1 }
                found += index.postingGroups.others(of: "k\(i)").isEmpty ? 0 : 1
            }
            XCTAssertGreaterThan(found, 0)
        }
    }

    func testAlsoPostedWording() {
        XCTAssertNil(JobListPresentation.alsoPosted([]))
        XCTAssertEqual(JobListPresentation.alsoPosted([job("a", "A", "T", age: 12)]), "Also posted 12d ago")
        XCTAssertEqual(JobListPresentation.alsoPosted([job("a", "A", "T", age: 0)]), "Also posted today")
        XCTAssertEqual(JobListPresentation.alsoPosted([job("a", "A", "T")]), "Also posted once more")
        var seen = job("a", "A", "T", age: 3)
        seen.freshSource = .seen
        XCTAssertEqual(JobListPresentation.alsoPosted([seen]), "Also posted ~3d ago")
        XCTAssertEqual(JobListPresentation.alsoPosted([seen, seen, seen]), "3 other postings")
    }

    // MARK: monogram

    func testMonogramInitials() {
        XCTAssertEqual(CompanyMonogram(company: "Acme Robotics").initials, "AR")
        XCTAssertEqual(CompanyMonogram(company: "OpenAI").initials, "O")
        XCTAssertEqual(CompanyMonogram(company: "  the big  three corp ").initials, "TB")
        XCTAssertEqual(CompanyMonogram(company: "& - Acme").initials, "A", "punctuation-only words are skipped")
        XCTAssertEqual(CompanyMonogram(company: "").initials, "?")
        XCTAssertEqual(CompanyMonogram(company: " \n\t").initials, "?")
        XCTAssertEqual(CompanyMonogram(company: "🚀🚀").initials, "🚀", "no letter: the first visible character")
        XCTAssertEqual(CompanyMonogram(company: "شركة النور").initials.count, 2)
        XCTAssertEqual(CompanyMonogram(company: "élan vital").initials, "ÉV")
        XCTAssertEqual(CompanyMonogram(company: String(repeating: "x ", count: 10_000)).initials, "XX")
    }

    func testMonogramHueIsStableAndFolded() {
        // Golden values from an independent FNV-1a (32-bit) over the folded name, mod 360.
        XCTAssertEqual(CompanyMonogram(company: "Acme").hue, 55.0 / 360)
        XCTAssertEqual(CompanyMonogram(company: " ACME ").hue, 55.0 / 360)
        XCTAssertEqual(CompanyMonogram(company: "Anthropic").hue, 355.0 / 360)
        XCTAssertEqual(CompanyMonogram(company: "Café").hue, 256.0 / 360)
        XCTAssertEqual(CompanyMonogram(company: "Cafe").hue, CompanyMonogram(company: "Café").hue)
        for name in ["", " ", "🚀", "شركة", String(repeating: "z", count: 5000)] {
            let h = CompanyMonogram(company: name).hue
            XCTAssertTrue(h >= 0 && h < 1, name)
        }
    }

    // MARK: score

    func testScoreDisplayClampsAndRefusesNonFinite() {
        XCTAssertEqual(JobScore.display(87.4), 87)
        XCTAssertEqual(JobScore.display(87.5), 88)
        XCTAssertEqual(JobScore.display(-5), 0)
        XCTAssertEqual(JobScore.display(250), 100)
        XCTAssertNil(JobScore.display(nil))
        XCTAssertNil(JobScore.display(.nan))
        XCTAssertNil(JobScore.display(.infinity))
        XCTAssertNil(JobScore.display(-.infinity))
    }

    func testScoreGradeCutPointsMatchTheBars() {
        XCTAssertEqual(JobScore.grade(60), .high)
        XCTAssertEqual(JobScore.grade(59), .medium)
        XCTAssertEqual(JobScore.grade(35), .medium)
        XCTAssertEqual(JobScore.grade(34), .low)
        XCTAssertEqual(JobScore.grade(0), .low)
    }

    func testRowScoreFollowsTheSort() {
        var j = job("a", "A", "T")
        XCTAssertNil(JobScore.forRow(j, sort: .standard), "no score is no badge, not a zero")
        j.relevance = 80
        XCTAssertEqual(JobScore.forRow(j, sort: .standard)?.basis, .relevance, "priority absent: relevance")
        j.priority = 45
        XCTAssertEqual(JobScore.forRow(j, sort: .standard), JobScore(value: 45, basis: .priority, grade: .medium))
        XCTAssertEqual(JobScore.forRow(j, sort: .fresh)?.value, 45)
        XCTAssertEqual(JobScore.forRow(j, sort: .relevance), JobScore(value: 80, basis: .relevance, grade: .high))
        j.priority = .nan
        XCTAssertEqual(JobScore.forRow(j, sort: .priority)?.basis, .relevance, "NaN priority falls back")
        j.relevance = .nan
        XCTAssertNil(JobScore.forRow(j, sort: .priority))
    }

    // MARK: state lines

    func testSortCaptionNamesSortAndBadge() {
        XCTAssertEqual(JobListPresentation.sortCaption(.standard), "Sorted by Rank, then fit. Badge: priority.")
        XCTAssertEqual(JobListPresentation.sortCaption(.relevance), "Sorted by Relevance. Badge: relevance.")
        for s in JobSort.allCases { XCTAssertTrue(JobListPresentation.sortCaption(s).contains(s.title)) }
    }

    func testCountsAreUnknownNotZero() {
        XCTAssertNil(JobListPresentation.count(nil, .new))
        var page = JobsPage(view: "new", jobs: [], total: 0, shown: 0, counts: ["new": 0])
        XCTAssertEqual(JobListPresentation.count(page, .new), 0, "a reported zero is a zero")
        XCTAssertNil(JobListPresentation.count(page, .saved), "a count vani did not send is unknown")
        page.counts["saved"] = 4
        XCTAssertEqual(JobListPresentation.count(page, .saved), 4)
    }

    func testTriageBannerAndCapNotice() {
        let us = Locale(identifier: "en_US")
        XCTAssertNil(JobListPresentation.triageBanner(nil, locale: us), "unknown pending is not shown as zero")
        XCTAssertNil(JobListPresentation.triageBanner(PendingTriage(total: 0, matching: 0, companies: []), locale: us))
        XCTAssertEqual(JobListPresentation.triageBanner(PendingTriage(total: 1186, matching: 1186, companies: []), locale: us),
                       "1,186 awaiting triage")
        XCTAssertEqual(JobListPresentation.capNotice(shown: 1000, total: 1682, locale: us), "Showing 1,000 of 1,682")
        XCTAssertNil(JobListPresentation.capNotice(shown: 5, total: 5, locale: us))
        XCTAssertNil(JobListPresentation.capNotice(shown: 9, total: 3, locale: us))
        XCTAssertNil(JobListPresentation.capNotice(shown: -1, total: 3, locale: us))
    }

    private func insight(_ json: String) throws -> JobsInsight {
        try JobsClient.decoder.decode(JobsInsight.self, from: Data(json.utf8))
    }

    func testInsightWarningShownOnlyWhenPresent() throws {
        let w = "knowledge-base matching has no scores yet; run `vani semantic warm`"
        XCTAssertEqual(JobListPresentation.insightWarning(try insight(#"{"target":true,"warning":"\#(w)"}"#)), w)
        XCTAssertEqual(JobListPresentation.insightWarning(try insight(#"{"target":true,"warning":"  \#(w)\n"}"#)), w, "trimmed")
        XCTAssertNil(JobListPresentation.insightWarning(nil), "no insight block: an older vani")
        XCTAssertNil(JobListPresentation.insightWarning(try insight(#"{"target":true}"#)))
        XCTAssertNil(JobListPresentation.insightWarning(try insight(#"{"target":true,"warning":null}"#)))
        XCTAssertNil(JobListPresentation.insightWarning(try insight(#"{"target":true,"warning":""}"#)))
        XCTAssertNil(JobListPresentation.insightWarning(try insight(#"{"target":true,"warning":" \t\n "}"#)))
    }

    func testParagraphs() {
        XCTAssertEqual(JobListPresentation.paragraphs(""), [])
        XCTAssertEqual(JobListPresentation.paragraphs(" \n \n\t"), [])
        XCTAssertEqual(JobListPresentation.paragraphs("One\r\nstill one\r\n\r\n\r\nTwo\n  \nThree "),
                       ["One\nstill one", "Two", "Three"])
        XCTAssertEqual(JobListPresentation.paragraphs("- a\n- b"), ["- a\n- b"])
        let big = (0..<10_000).map { "p\($0)" }.joined(separator: "\n\n")
        XCTAssertEqual(JobListPresentation.paragraphs(big).count, 10_000)
    }
}
