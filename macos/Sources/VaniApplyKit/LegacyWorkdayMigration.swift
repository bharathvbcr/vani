import Foundation

// One-time, idempotent migration of pre-#366 Workday legacy keys in ResumeStore
// (resumes/index.json) and BankStore (bank.json) using local job ledger requisition
// identity (`vani jobs find --legacy-workday --url <key>`).
//
// Pre-#366 Workday keys omitted intermediate requisition ID segments and job-naming
// query parameters (`scheme://host/site/job/<slug>`). Re-keying happens ONLY when the
// ledger confirms exactly one distinct Workday requisition for that legacy key and no
// target binding already exists. Legacy entries with zero or multiple ledger matches
// (or an existing target binding) are left unmigrated and marked `reuseOnly = true`
// so they are never auto-filled or deleted by a single requisition's remove action.
// If the ledger is unavailable, unreadable, or torn, migration aborts without mutating
// any store or recording the completion marker.

public enum LegacyWorkdayMigration {
    public static let schemaVersion = 1
    public static let markerFileName = "workday-legacy-migration.v1.json"

    public struct Marker: Codable, Equatable, Sendable {
        public var version: Int
        public var completedAt: String
        public var migratedResumes: Int
        public var quarantinedResumes: Int
        public var migratedAnswers: Int
        public var quarantinedAnswers: Int

        public init(version: Int = LegacyWorkdayMigration.schemaVersion, completedAt: String = isoNow(),
                    migratedResumes: Int = 0, quarantinedResumes: Int = 0,
                    migratedAnswers: Int = 0, quarantinedAnswers: Int = 0) {
            self.version = version
            self.completedAt = completedAt
            self.migratedResumes = migratedResumes
            self.quarantinedResumes = quarantinedResumes
            self.migratedAnswers = migratedAnswers
            self.quarantinedAnswers = quarantinedAnswers
        }
    }

    public enum Outcome: Equatable, Sendable {
        case alreadyCompleted
        case ledgerUnavailable(String)
        case completed(Marker)
    }

    private enum Resolution {
        case unique(String)
        case quarantine
    }

    public static func markerURL(in directory: URL) -> URL {
        directory.appendingPathComponent(markerFileName)
    }

    public static func hasCompleted(in directory: URL) -> Bool {
        let url = markerURL(in: directory)
        guard let data = try? Data(contentsOf: url),
              let marker = try? JSONDecoder().decode(Marker.self, from: data) else {
            return false
        }
        return marker.version >= schemaVersion
    }

    /// Inspect stored resume bindings and review answers for Workday legacy keys, verify each
    /// against the local job ledger, atomically re-key unambiguous single-match entries under
    /// each store's advisory lock, quarantine zero/multi-match entries as `reuseOnly`, and
    /// record an atomic completion marker so the migration runs once per upgrade.
    @discardableResult
    public static func run(bankStore: BankStore, resumeStore: ResumeStore,
                           ledger: LegacyWorkdayLedgerLookup, now: Date = Date()) throws -> Outcome {
        if hasCompleted(in: bankStore.directory) {
            return .alreadyCompleted
        }

        // Gather candidate legacy Workday keys under shared locks before touching the ledger.
        var candidateSet: Set<String> = []
        for item in try resumeStore.catalog() where !item.reuseOnly && ResumePageKey.isWorkdayLegacyKey(item.key) {
            candidateSet.insert(item.key)
        }
        let bankSnap = try bankStore.read()
        for answer in bankSnap.bank.answers.values {
            guard answer.review, answer.reuseOnly != true,
                  let pk = answer.postingKey, ResumePageKey.isWorkdayLegacyKey(pk) else { continue }
            candidateSet.insert(pk)
        }

        // Query the local job ledger outside store locks. Abort without mutating stores or
        // writing the marker if the ledger is unavailable, unreadable, or torn.
        var resolutions: [String: Resolution] = [:]
        for key in candidateSet.sorted() {
            let match: JobMatch
            do {
                match = try ledger.findLegacyWorkday(url: key)
            } catch {
                return .ledgerUnavailable(String(describing: error))
            }
            if match.torn == true {
                return .ledgerUnavailable("the local job ledger is torn")
            }
            if match.matches == 1, match.ambiguous != true,
               let target = match.postingKey, !target.isEmpty {
                resolutions[key] = .unique(target)
            } else {
                resolutions[key] = .quarantine
            }
        }

        // Apply atomically to ResumeStore under resumes/index.lock.
        let resumeCounts: (migrated: Int, quarantined: Int)
        if resolutions.isEmpty {
            resumeCounts = (0, 0)
        } else {
            resumeCounts = try resumeStore.mutateIndex { entries in
                var changed = false
                var migrated = 0
                var quarantined = 0
                for key in entries.keys.sorted() {
                    guard let resolution = resolutions[key],
                          var entry = entries[key],
                          entry.reuseOnly != true else { continue }
                    switch resolution {
                    case .unique(let target):
                        if target == key {
                            continue
                        }
                        if entries[target] != nil {
                            // Never overwrite an existing full postingKey binding.
                            entry.reuseOnly = true
                            entries[key] = entry
                            quarantined += 1
                            changed = true
                        } else {
                            entry.reuseOnly = nil
                            entries[target] = entry
                            entries.removeValue(forKey: key)
                            migrated += 1
                            changed = true
                        }
                    case .quarantine:
                        entry.reuseOnly = true
                        entries[key] = entry
                        quarantined += 1
                        changed = true
                    }
                }
                return (changed, (migrated, quarantined))
            }
        }

        // Apply atomically to BankStore under bank.lock.
        let answerCounts: (migrated: Int, quarantined: Int)
        if resolutions.isEmpty {
            answerCounts = (0, 0)
        } else {
            answerCounts = try bankStore.updateIfChanged { bank in
                var changed = false
                var migrated = 0
                var quarantined = 0
                for answerKey in bank.answers.keys.sorted() {
                    guard var answer = bank.answers[answerKey],
                          answer.review,
                          answer.reuseOnly != true,
                          let pk = answer.postingKey,
                          let resolution = resolutions[pk] else { continue }
                    switch resolution {
                    case .unique(let target):
                        if target == pk {
                            continue
                        }
                        answer.postingKey = target
                        answer.reuseOnly = nil
                        bank.answers[answerKey] = answer
                        migrated += 1
                        changed = true
                    case .quarantine:
                        answer.reuseOnly = true
                        bank.answers[answerKey] = answer
                        quarantined += 1
                        changed = true
                    }
                }
                return (changed, (migrated, quarantined))
            }
        }

        let marker = Marker(
            version: schemaVersion,
            completedAt: isoNow(now),
            migratedResumes: resumeCounts.migrated,
            quarantinedResumes: resumeCounts.quarantined,
            migratedAnswers: answerCounts.migrated,
            quarantinedAnswers: answerCounts.quarantined
        )
        try FileManager.default.createDirectory(at: bankStore.directory, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        let enc = JSONEncoder()
        enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        try atomicWrite(try enc.encode(marker), to: markerURL(in: bankStore.directory),
                        what: "the legacy Workday migration marker")
        return .completed(marker)
    }
}
