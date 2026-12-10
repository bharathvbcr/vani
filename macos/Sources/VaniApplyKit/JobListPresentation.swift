import Foundation

// Pure presentation rules for the Jobs pane: which postings are the same role,
// a company's monogram, the score a row shows, and the wording of the list's
// state lines. No SwiftUI here, so each rule is tested without a window.

/// Postings of one role. Boards repost a role (a new requisition, a second
/// location), so the same company and title can appear under several keys.
public struct PostingGroups: Equatable, Sendable {
    /// An empty grouping, with no postings.
    public static let empty = PostingGroups([])

    /// Job keys by group, in the order each group first appears in the list.
    public let groups: [[String]]
    /// Multi-posting groups keyed by a stable group ID (O(N) total storage).
    private let membersByGroupID: [Int: [Job]]
    /// Maps a job key to its multi-posting group ID. Keys that stand alone are absent.
    private let groupIDByKey: [String: Int]
    /// True when the input contained the same job key more than once; incremental
    /// patches fall back to a full rebuild in that rare case to keep exact parity.
    private let hasDuplicateKeys: Bool

    /// Groups by the normalized (company, title). A job with a blank company or
    /// title is its own group: two unnamed postings are not known to be one role.
    public init(_ jobs: [Job]) {
        var out: [[String]] = []
        out.reserveCapacity(jobs.count)
        var slotByGroupKey: [String: (outIndex: Int, membersIndex: Int)] = [:]
        var allMembers: [[Job]] = []
        var seenKeys: Set<String> = []
        seenKeys.reserveCapacity(jobs.count)
        var duplicateKeys = false

        for job in jobs {
            if !seenKeys.insert(job.key).inserted {
                duplicateKeys = true
            }
            guard let k = JobListPresentation.groupKey(company: job.company, title: job.title) else {
                out.append([job.key])
                continue
            }
            if let slot = slotByGroupKey[k] {
                out[slot.outIndex].append(job.key)
                allMembers[slot.membersIndex].append(job)
            } else {
                let outIdx = out.count
                let memIdx = allMembers.count
                slotByGroupKey[k] = (outIdx, memIdx)
                out.append([job.key])
                allMembers.append([job])
            }
        }

        var members: [Int: [Job]] = [:]
        var idByKey: [String: Int] = [:]
        for (groupID, group) in allMembers.enumerated() where group.count > 1 {
            members[groupID] = group
            for job in group {
                idByKey[job.key] = groupID
            }
        }

        groups = out
        membersByGroupID = members
        groupIDByKey = idByKey
        hasDuplicateKeys = duplicateKeys
    }

    private init(groups: [[String]], membersByGroupID: [Int: [Job]], groupIDByKey: [String: Int], hasDuplicateKeys: Bool) {
        self.groups = groups
        self.membersByGroupID = membersByGroupID
        self.groupIDByKey = groupIDByKey
        self.hasDuplicateKeys = hasDuplicateKeys
    }

    /// The other postings of the same role, in list order. Empty when this one
    /// stands alone or the key is unknown.
    public func others(of key: String) -> [Job] {
        guard let groupID = groupIDByKey[key], let members = membersByGroupID[groupID] else { return [] }
        // A repeated key is one posting listed twice, not a sibling.
        return members.filter { $0.key != key }
    }

    /// Incrementally replaces a job whose company and title did not change (a mark, stage or
    /// note write), avoiding Unicode folding and full re-grouping.
    func replacing(key: String, with updated: Job, fallbackJobs: [Job]) -> PostingGroups {
        guard !hasDuplicateKeys else { return PostingGroups(fallbackJobs) }
        guard let groupID = groupIDByKey[key], var members = membersByGroupID[groupID],
              let idx = members.firstIndex(where: { $0.key == key }) else {
            return self
        }
        members[idx] = updated
        var nextMembers = membersByGroupID
        nextMembers[groupID] = members
        return PostingGroups(groups: groups, membersByGroupID: nextMembers, groupIDByKey: groupIDByKey, hasDuplicateKeys: false)
    }

    /// Incrementally removes a job that left the page, avoiding Unicode folding and full re-grouping.
    func removing(key: String, fallbackJobs: [Job]) -> PostingGroups {
        guard !hasDuplicateKeys else { return PostingGroups(fallbackJobs) }
        var nextGroups = groups
        for i in nextGroups.indices {
            if let pos = nextGroups[i].firstIndex(of: key) {
                if nextGroups[i].count == 1 {
                    nextGroups.remove(at: i)
                } else {
                    nextGroups[i].remove(at: pos)
                    if pos == 0 {
                        // Removing a group's first element changes its first-appearance position
                        // to that of its new leader. Reposition it in O(N) without Unicode folding.
                        let moved = nextGroups.remove(at: i)
                        var indexByKey: [String: Int] = Dictionary(minimumCapacity: fallbackJobs.count)
                        for (idx, job) in fallbackJobs.enumerated() {
                            indexByKey[job.key] = idx
                        }
                        let leaderPos = indexByKey[moved[0]] ?? .max
                        let insertAt = nextGroups.firstIndex { group in
                            (indexByKey[group[0]] ?? .max) > leaderPos
                        } ?? nextGroups.endIndex
                        nextGroups.insert(moved, at: insertAt)
                    }
                }
                break
            }
        }
        var nextMembers = membersByGroupID
        var nextIDByKey = groupIDByKey
        if let groupID = nextIDByKey.removeValue(forKey: key), var members = nextMembers[groupID] {
            members.removeAll { $0.key == key }
            if members.count <= 1 {
                nextMembers.removeValue(forKey: groupID)
                for remaining in members {
                    nextIDByKey.removeValue(forKey: remaining.key)
                }
            } else {
                nextMembers[groupID] = members
            }
        }
        return PostingGroups(groups: nextGroups, membersByGroupID: nextMembers, groupIDByKey: nextIDByKey, hasDuplicateKeys: false)
    }

    public static func == (lhs: PostingGroups, rhs: PostingGroups) -> Bool {
        guard lhs.groups == rhs.groups,
              lhs.groupIDByKey.count == rhs.groupIDByKey.count else { return false }
        for (key, lhsID) in lhs.groupIDByKey {
            guard let rhsID = rhs.groupIDByKey[key],
                  lhs.membersByGroupID[lhsID] == rhs.membersByGroupID[rhsID] else { return false }
        }
        return true
    }
}

/// Immutable, pre-indexed snapshot of a `JobsPage`, built off the main actor so
/// list rows, toolbar menus, detail views, and Insights charts read derived
/// collections in O(1) without scanning or folding on `@MainActor`.
public struct IndexedJobsPage: Equatable, Sendable {
    public let page: JobsPage
    public let postingGroups: PostingGroups
    public let byKey: [String: Job]
    public let keys: [String]
    public let withoutPossibleDuplicates: [Job]
    public let withoutPossibleDuplicatesKeys: [String]
    public let scatterPoints: [Job]

    public var jobs: [Job] { page.jobs }

    public init(_ page: JobsPage) {
        self.page = page
        self.postingGroups = PostingGroups(page.jobs)

        var byKey: [String: Job] = Dictionary(minimumCapacity: page.jobs.count)
        var keys: [String] = []
        keys.reserveCapacity(page.jobs.count)
        var withoutDups: [Job] = []
        var withoutDupKeys: [String] = []
        var scatter: [Job] = []

        for job in page.jobs {
            keys.append(job.key)
            if byKey[job.key] == nil {
                byKey[job.key] = job
            }
            if (job.dupCandidateOf ?? "").isEmpty {
                withoutDups.append(job)
                withoutDupKeys.append(job.key)
            }
            if job.ageDays != nil && job.relevance != nil {
                scatter.append(job)
            }
        }

        self.byKey = byKey
        self.keys = keys
        self.withoutPossibleDuplicates = withoutDups
        self.withoutPossibleDuplicatesKeys = withoutDupKeys
        self.scatterPoints = scatter
    }

    private init(page: JobsPage, postingGroups: PostingGroups, byKey: [String: Job], keys: [String],
                 withoutPossibleDuplicates: [Job], withoutPossibleDuplicatesKeys: [String], scatterPoints: [Job]) {
        self.page = page
        self.postingGroups = postingGroups
        self.byKey = byKey
        self.keys = keys
        self.withoutPossibleDuplicates = withoutPossibleDuplicates
        self.withoutPossibleDuplicatesKeys = withoutPossibleDuplicatesKeys
        self.scatterPoints = scatterPoints
    }

    /// Rows shown in the list, with possible duplicates hidden when requested.
    public func visibleJobs(hidingDuplicates: Bool) -> [Job] {
        hidingDuplicates ? withoutPossibleDuplicates : page.jobs
    }

    /// Keys of the rows shown in the list, in list order.
    public func visibleKeys(hidingDuplicates: Bool) -> [String] {
        hidingDuplicates ? withoutPossibleDuplicatesKeys : keys
    }

    /// Incrementally patches the snapshot after a mark, stage or note write, keeping
    /// exact parity with `IndexedJobsPage(page.patched(with:minRelevance:)!)` without
    /// re-indexing or Unicode-folding the whole page.
    public func patched(with reply: Job, minRelevance: Int?) -> IndexedJobsPage? {
        guard let nextPage = page.patched(with: reply, minRelevance: minRelevance),
              let oldIndex = page.jobs.firstIndex(where: { $0.key == reply.key }) else { return nil }
        let old = page.jobs[oldIndex]
        let hasDuplicateKeys = byKey.count != page.jobs.count

        if nextPage.jobs.count == page.jobs.count {
            // In-place update: `Job.withWrite` only updates mark/stage/note fields,
            // never key, company, title, dupCandidateOf, ageDays, or relevance.
            let updated = nextPage.jobs[oldIndex]
            var nextByKey = byKey
            nextByKey[updated.key] = updated

            var nextWithoutDups = withoutPossibleDuplicates
            if (old.dupCandidateOf ?? "").isEmpty,
               let idx = nextWithoutDups.firstIndex(where: { $0.key == updated.key }) {
                nextWithoutDups[idx] = updated
            }

            var nextScatter = scatterPoints
            if old.ageDays != nil && old.relevance != nil,
               let idx = nextScatter.firstIndex(where: { $0.key == updated.key }) {
                nextScatter[idx] = updated
            }

            let nextGroups = postingGroups.replacing(key: updated.key, with: updated, fallbackJobs: nextPage.jobs)
            return IndexedJobsPage(
                page: nextPage,
                postingGroups: nextGroups,
                byKey: nextByKey,
                keys: keys,
                withoutPossibleDuplicates: nextWithoutDups,
                withoutPossibleDuplicatesKeys: withoutPossibleDuplicatesKeys,
                scatterPoints: nextScatter
            )
        }

        // Row removed from the page.
        if hasDuplicateKeys {
            return IndexedJobsPage(nextPage)
        }

        var nextByKey = byKey
        nextByKey.removeValue(forKey: old.key)

        var nextKeys = keys
        nextKeys.remove(at: oldIndex)

        var nextWithoutDups = withoutPossibleDuplicates
        var nextWithoutDupKeys = withoutPossibleDuplicatesKeys
        if (old.dupCandidateOf ?? "").isEmpty,
           let idx = nextWithoutDups.firstIndex(where: { $0.key == old.key }) {
            nextWithoutDups.remove(at: idx)
            nextWithoutDupKeys.remove(at: idx)
        }

        var nextScatter = scatterPoints
        if old.ageDays != nil && old.relevance != nil,
           let idx = nextScatter.firstIndex(where: { $0.key == old.key }) {
            nextScatter.remove(at: idx)
        }

        let nextGroups = postingGroups.removing(key: old.key, fallbackJobs: nextPage.jobs)
        return IndexedJobsPage(
            page: nextPage,
            postingGroups: nextGroups,
            byKey: nextByKey,
            keys: nextKeys,
            withoutPossibleDuplicates: nextWithoutDups,
            withoutPossibleDuplicatesKeys: nextWithoutDupKeys,
            scatterPoints: nextScatter
        )
    }
}

/// A company's identity mark: up to two initials and a stable hue.
public struct CompanyMonogram: Equatable, Sendable {
    public let initials: String
    /// 0..<1, from a hash that is the same on every launch and every Mac.
    public let hue: Double

    public init(company: String) {
        initials = Self.initials(of: company)
        hue = Self.hue(of: company)
    }

    /// First letter or digit of the first two words ("Acme Robotics" is "AR",
    /// "OpenAI" is "O"). A name with none (an emoji) uses its first visible
    /// character; a blank name uses "?".
    static func initials(of company: String) -> String {
        var picked: [String] = []
        for word in company.split(whereSeparator: \.isWhitespace) {
            guard let c = word.first(where: { $0.isLetter || $0.isNumber }) else { continue }
            picked.append(String(c).uppercased())
            if picked.count == 2 { break }
        }
        if !picked.isEmpty { return picked.joined() }
        if let c = company.first(where: { !$0.isWhitespace }) { return String(c) }
        return "?"
    }

    /// FNV-1a over the folded name's unicode scalars. Swift's `hashValue` is
    /// seeded per process, so it would recolour every company on each launch.
    static func hue(of company: String) -> Double {
        var h: UInt32 = 2_166_136_261
        for s in JobListPresentation.normalized(company).unicodeScalars {
            h ^= s.value
            h = h &* 16_777_619
        }
        return Double(h % 360) / 360
    }
}

/// The score a row shows, and the word for how it grades.
public struct JobScore: Equatable, Sendable {
    public enum Basis: String, Sendable { case priority, relevance }
    public enum Grade: Sendable { case high, medium, low }

    /// 0-100, rounded.
    public let value: Int
    public let basis: Basis
    public let grade: Grade

    /// The cut points the score bars use: 60 and up is high, 35 and up medium.
    public static func grade(_ v: Int) -> Grade { v >= 60 ? .high : v >= 35 ? .medium : .low }

    /// A finite score clamped to 0...100; nil for a missing or NaN/infinite one.
    /// A check that could not run is not drawn as a zero.
    public static func display(_ v: Double?) -> Int? {
        guard let v, v.isFinite else { return nil }
        return Int(min(max(v, 0), 100).rounded())
    }

    /// The score the list's sort ranks by: relevance for the Relevance sort,
    /// priority for every other, each falling back to the other when absent.
    public static func forRow(_ job: Job, sort: JobSort) -> JobScore? {
        // An untriaged posting has no score; one a reply carried anyway is not drawn.
        guard !job.isUntriaged else { return nil }
        let order: [Basis] = sort == .relevance ? [.relevance, .priority] : [.priority, .relevance]
        for basis in order {
            if let v = display(basis == .priority ? job.priority : job.relevance) {
                return JobScore(value: v, basis: basis, grade: grade(v))
            }
        }
        return nil
    }

    public var helpText: String {
        switch basis {
        case .priority: "Priority \(value) of 100: relevance discounted by age"
        case .relevance: "Relevance \(value) of 100: overlap with your target summary and the role's rank or fit"
        }
    }
}

public enum JobListPresentation {
    /// Lower-cased, accents folded, runs of whitespace collapsed.
    public static func normalized(_ s: String) -> String {
        s.folding(options: [.caseInsensitive, .diacriticInsensitive], locale: nil)
            .split(whereSeparator: \.isWhitespace)
            .joined(separator: " ")
    }

    /// The identity of a role, or nil when the company or title is blank.
    public static func groupKey(company: String, title: String) -> String? {
        let c = normalized(company), t = normalized(title)
        guard !c.isEmpty, !t.isEmpty else { return nil }
        return c + "\u{1F}" + t
    }

    /// The sort in words, and which score the badge shows.
    public static func sortCaption(_ sort: JobSort, view: JobView = .new) -> String {
        guard view.isRanked else {
            return "Sorted by \(sort.title). Not triaged yet: no fit, relevance or priority until a run reads these."
        }
        let badge = sort == .relevance ? "relevance" : "priority"
        return "Sorted by \(sort.title). Badge: \(badge)."
    }

    /// "Also posted 12d ago" for one other posting, "3 other postings" for more;
    /// nil when the role stands alone.
    public static func alsoPosted(_ others: [Job]) -> String? {
        switch others.count {
        case 0: return nil
        case 1:
            guard let age = others[0].ageLabel else { return "Also posted once more" }
            return age.hasSuffix("today") ? "Also posted today" : "Also posted \(age) ago"
        default: return "\(others.count) other postings"
        }
    }

    /// The count a view tab shows, or nil when the page or its count is unknown.
    /// Unknown is not zero.
    public static func count(_ page: JobsPage?, _ view: JobView) -> Int? {
        page?.counts[view.rawValue]
    }

    /// "1,186 awaiting triage", or nil when the count is unknown or nothing waits.
    public static func triageBanner(_ pending: PendingTriage?, locale: Locale = .current) -> String? {
        guard let pending, pending.total > 0 else { return nil }
        return "\(pending.total.formatted(.number.locale(locale))) awaiting triage"
    }

    /// Vani's `insight.warning` (a fixed sentence, never posting text) for the
    /// banner above the list, trimmed; nil when it is absent, empty or blank.
    public static func insightWarning(_ insight: JobsInsight?) -> String? {
        guard let w = insight?.warning?.trimmingCharacters(in: .whitespacesAndNewlines), !w.isEmpty else { return nil }
        return w
    }

    /// "Showing 1,000 of 1,682", or nil when the list is whole or the numbers
    /// make no sense.
    public static func capNotice(shown: Int, total: Int, locale: Locale = .current) -> String? {
        guard shown >= 0, total > shown else { return nil }
        let n = IntegerFormatStyle<Int>.number.locale(locale)
        return "Showing \(shown.formatted(n)) of \(total.formatted(n))"
    }

    /// A description as paragraphs: split at blank lines, line breaks inside a
    /// paragraph kept (bullets), surrounding whitespace trimmed, empties dropped.
    public static func paragraphs(_ text: String) -> [String] {
        var out: [String] = []
        var current: [Substring] = []
        func flush() {
            let p = current.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
            if !p.isEmpty { out.append(p) }
            current = []
        }
        for line in text.replacingOccurrences(of: "\r\n", with: "\n").replacingOccurrences(of: "\r", with: "\n")
            .split(separator: "\n", omittingEmptySubsequences: false) {
            if line.allSatisfy(\.isWhitespace) { flush() } else { current.append(line) }
        }
        flush()
        return out
    }
}
