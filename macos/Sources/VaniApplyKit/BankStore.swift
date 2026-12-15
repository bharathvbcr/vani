import Foundation

/// The bank as stored, with the revision a writer must name to replace it.
public struct Snapshot: Equatable, Sendable {
    public let rev: Int
    public let bank: Bank

    public init(rev: Int, bank: Bank) {
        self.rev = rev
        self.bank = bank
    }
}

public enum PutResult: Equatable, Sendable {
    case stored(rev: Int, droppedSecret: Int)
    /// Someone else wrote first; this is what they wrote.
    case conflict(Snapshot)
}

public enum ReplaceResult: Equatable, Sendable {
    case stored(Snapshot, droppedSecret: Int)
    /// Someone else wrote first; this is what they wrote.
    case conflict(Snapshot)
}

/// Who wrote, for the activity log.
public enum Source: String, Codable, Sendable {
    case chrome, safari, app
}

/// One activity-log line. It never holds answer values or question text.
public struct ActivityEntry: Codable, Equatable, Sendable {
    public enum Event: String, Codable, CaseIterable, Sendable {
        case capture, fill, edit, delete, `import`, export, settings, draft, resume, cover
    }
    public var at: String
    public var source: Source
    public var event: Event
    public var host: String?
    public var counts: [String: Int]?

    public init(at: String = isoNow(), source: Source, event: Event, host: String? = nil, counts: [String: Int]? = nil) {
        self.at = at
        self.source = source
        self.event = event
        self.host = host
        self.counts = counts
    }
}

// The single shared answer bank, used by three processes: the Chrome native
// host, the sandboxed Safari extension and the control app. Writes are
// serialized with an advisory lock on a sibling file and land atomically
// (write to a temporary file, then rename), so a reader never sees half a
// bank. Every write names the revision it read (compare-and-swap), so two
// browsers capturing at once cannot silently drop each other's answers.
// A corrupt file is reported, never replaced: the next write would otherwise
// erase every answer.

public enum PathProbe {
    /// A path classified without opening it. `stat` is used only to follow a symlink's target type
    /// and size; a FIFO is never opened, so the check cannot block.
    public enum Leaf: Equatable, Sendable {
        case absent
        case regular(Int64)
        case danglingLink
        case notRegular
        case unavailable
    }

    /// True only when lstat reports ENOENT: nothing at all, not even a symlink. A dangling symlink is
    /// present (lstat succeeds), and so is any path lstat cannot answer for (permissions, ELOOP).
    static func isAbsent(_ url: URL) -> Bool {
        var st = stat()
        return lstat(url.path, &st) != 0 && errno == ENOENT
    }

    public static func leaf(_ url: URL) -> Leaf {
        var listed = stat()
        if lstat(url.path, &listed) != 0 {
            return errno == ENOENT ? .absent : .unavailable
        }
        if (listed.st_mode & S_IFMT) == S_IFLNK {
            var followed = stat()
            if stat(url.path, &followed) != 0 {
                return errno == ENOENT ? .danglingLink : .unavailable
            }
            guard (followed.st_mode & S_IFMT) == S_IFREG else { return .notRegular }
            return .regular(Int64(followed.st_size))
        }
        guard (listed.st_mode & S_IFMT) == S_IFREG else { return .notRegular }
        return .regular(Int64(listed.st_size))
    }
}

public final class BankStore: @unchecked Sendable {
    public let directory: URL
    var bankURL: URL { directory.appendingPathComponent("bank.json") }
    public var preImportBackupURL: URL { directory.appendingPathComponent("bank.pre-import.json") }
    var lockURL: URL { directory.appendingPathComponent("bank.lock") }
    var activityURL: URL { directory.appendingPathComponent("activity.jsonl") }

    /// Activity log size at which it is rotated to activity.1.jsonl.
    let maxActivityBytes: Int
    /// How long a lock may be waited for. A writer holds it for one small file
    /// write, so five seconds of contention means something is stuck.
    let lockWait: TimeInterval
    public let sqlite: SQLiteBankStore?

    public init(directory: URL, maxActivityBytes: Int = 512 * 1024, lockWait: TimeInterval = 5) {
        self.directory = directory
        self.maxActivityBytes = maxActivityBytes
        self.lockWait = lockWait
        self.sqlite = try? SQLiteBankStore(directory: directory)
    }

    /// What identifies the activity log's contents without reading it: each
    /// file's size and modification time. A changed stamp means
    /// recentActivity() would return something new. The log is appended by
    /// every process without changing the bank's revision, so the revision
    /// alone cannot say that.
    public struct ActivityStamp: Equatable, Sendable {
        var sizes: [Int64?]
        var modified: [Date?]
    }

    public func activityStamp() -> ActivityStamp {
        var stamp = ActivityStamp(sizes: [], modified: [])
        for url in [activityURL, directory.appendingPathComponent("activity.1.jsonl")] {
            let a = try? FileManager.default.attributesOfItem(atPath: url.path)
            stamp.sizes.append((a?[.size] as? NSNumber)?.int64Value)
            stamp.modified.append(a?[.modificationDate] as? Date)
        }
        return stamp
    }

    /// What identifies bank.json's contents without reading it: size, modification time and inode.
    /// A write replaces the file by rename, so even a same-size write in the same clock tick has a
    /// new inode. A missing file stamps as all nil.
    public struct BankStamp: Equatable, Sendable {
        var size: Int64?
        var modifiedNanoseconds: Int64?
        var inode: UInt64?

        init(size: Int64? = nil, modifiedNanoseconds: Int64? = nil, inode: UInt64? = nil) {
            self.size = size
            self.modifiedNanoseconds = modifiedNanoseconds
            self.inode = inode
        }
    }

    public func bankStamp() -> BankStamp {
        var st = stat()
        guard stat(bankURL.path, &st) == 0 else { return BankStamp() }
        let modified = Int64(st.st_mtimespec.tv_sec) * 1_000_000_000 + Int64(st.st_mtimespec.tv_nsec)
        return BankStamp(size: Int64(st.st_size), modifiedNanoseconds: modified, inode: UInt64(st.st_ino))
    }

    /// The store in the App Group container shared by the app and both browser extensions.
    public static func shared() throws -> BankStore {
        try BankStore(directory: AppGroup.storeDirectory())
    }

    private struct StoredFile: Codable {
        let rev: Int
        let bank: Bank
    }

    public func read() throws -> Snapshot {
        try withLock(exclusive: false) { try readUnlocked() }
    }

    public func put(baseRev: Int, bank raw: Any) throws -> PutResult {
        let checked = try BankValidator.validate(raw)
        return try withLock(exclusive: true) {
            let current = try readUnlocked()
            if current.rev != baseRev { return .conflict(current) }
            let rev = current.rev + 1
            try writeUnlocked(StoredFile(rev: rev, bank: checked.bank))
            mirror(Snapshot(rev: rev, bank: checked.bank))
            return .stored(rev: rev, droppedSecret: checked.droppedSecret)
        }
    }

    public func put(baseRev: Int, bank: Bank) throws -> PutResult {
        try put(baseRev: baseRev, bank: bank.jsonObject())
    }

    /// Read, change and write under one lock, for the app's own edits.
    @discardableResult
    public func update(_ change: (inout Bank) throws -> Void) throws -> Snapshot {
        try withLock(exclusive: true) {
            let current = try readUnlocked()
            var bank = current.bank
            try change(&bank)
            let checked = try BankValidator.validate(bank)
            let next = StoredFile(rev: current.rev + 1, bank: checked.bank)
            try writeUnlocked(next)
            mirror(Snapshot(rev: next.rev, bank: next.bank))
            return Snapshot(rev: next.rev, bank: next.bank)
        }
    }

    /// The bank was written, but `bank.pre-import.json` could not be removed, so the answers from before
    /// the last import are still on disk. `snapshot` is the bank as written; the caller must not report
    /// the backup as gone.
    public struct BackupNotRemoved: Error, CustomStringConvertible {
        public let snapshot: Snapshot
        public let reason: String
        public var description: String {
            "the pre-import backup could not be removed and still holds the earlier answers (\(reason))"
        }
    }

    /// Remove the pre-import backup; one that is already gone counts as removed. Throws BackupNotRemoved
    /// when anything is still at that path afterwards.
    private func removePreImportBackupUnlocked(after snap: Snapshot) throws {
        let fm = FileManager.default
        do {
            try fm.removeItem(at: preImportBackupURL)
        } catch {
            // attributesOfItem does not follow a symlink: nil means nothing is left at the path.
            guard (try? fm.attributesOfItem(atPath: preImportBackupURL.path)) == nil else {
                throw BackupNotRemoved(snapshot: snap, reason: String(describing: error))
            }
        }
    }

    /// Clear all saved answers while preserving settings, bumping the revision so browser
    /// extensions observe the empty bank, and removing any pre-import backup. A backup that
    /// cannot be removed throws BackupNotRemoved after the bank was cleared.
    @discardableResult
    public func clearBank() throws -> Snapshot {
        try withLock(exclusive: true) {
            let current = try readUnlocked()
            var empty = Bank.empty
            empty.settings = current.bank.settings
            let next = StoredFile(rev: current.rev + 1, bank: empty)
            try writeUnlocked(next)
            let snap = Snapshot(rev: next.rev, bank: next.bank)
            mirror(snap)
            try removePreImportBackupUnlocked(after: snap)
            return snap
        }
    }

    /// Remove the activity log files (`activity.jsonl` and rotated `activity.1.jsonl`) under lock.
    /// Returns the log's stamp taken under that lock: the stamp of the empty log, so an entry
    /// appended after the lock is released changes it and is read on the next refresh.
    @discardableResult
    public func clearActivity() throws -> ActivityStamp {
        try withLock(exclusive: true) {
            let fm = FileManager.default
            for url in [activityURL, directory.appendingPathComponent("activity.1.jsonl")] {
                if fm.fileExists(atPath: url.path) {
                    try fm.removeItem(at: url)
                }
            }
            return activityStamp()
        }
    }

    /// Read the raw activity log (`activity.1.jsonl` followed by `activity.jsonl`) under shared lock.
    public func exportActivityData() throws -> Data {
        try withLock(exclusive: false) {
            // A log that exists but cannot be read is an error, never a shorter export presented as the whole log.
            var out = Data()
            let fm = FileManager.default
            for url in [directory.appendingPathComponent("activity.1.jsonl"), activityURL] where fm.fileExists(atPath: url.path) {
                out.append(try Data(contentsOf: url))
            }
            return out
        }
    }

    /// True when a pre-import backup file is present in the store directory.
    public func hasPreImportBackup() -> Bool {
        if case .regular = PathProbe.leaf(preImportBackupURL) { return true }
        return false
    }

    /// Atomically save a single pre-import backup copy of the current bank (`bank.pre-import.json`,
    /// overwriting any earlier backup so disk usage stays bounded) and replace `bank.json` with
    /// `incoming` under the exclusive store lock. When `baseRev` is supplied and another process
    /// wrote first, returns `.conflict(current)` without modifying `bank.json` or the backup.
    public func replaceWithBackup(bank incoming: Bank, baseRev: Int? = nil) throws -> ReplaceResult {
        try withLock(exclusive: true) {
            let current = try readUnlocked()
            if let baseRev, current.rev != baseRev {
                return .conflict(current)
            }
            let checked = try BankValidator.validate(incoming)
            try writeFileUnlocked(StoredFile(rev: current.rev, bank: current.bank), to: preImportBackupURL, what: "the pre-import bank backup")
            let next = StoredFile(rev: current.rev + 1, bank: checked.bank)
            try writeUnlocked(next)
            let snap = Snapshot(rev: next.rev, bank: next.bank)
            mirror(snap)
            return .stored(snap, droppedSecret: checked.droppedSecret)
        }
    }

    /// Restore the bank from the pre-import backup under the exclusive lock, bumping the revision
    /// so browser extensions observe the restored bank, and remove the backup file once restored.
    @discardableResult
    public func restorePreImportBackup() throws -> Snapshot {
        try withLock(exclusive: true) {
            let backup = try readStoredFileUnlocked(at: preImportBackupURL, what: "the pre-import bank backup", emptyIfAbsent: false)
            let current = try readUnlocked()
            let next = StoredFile(rev: current.rev + 1, bank: backup.bank)
            try writeUnlocked(next)
            let snap = Snapshot(rev: next.rev, bank: next.bank)
            mirror(snap)
            let removal = Result { try removePreImportBackupUnlocked(after: snap) }
            let dirFd = open(directory.path, O_RDONLY | O_CLOEXEC)
            if dirFd >= 0 {
                if fcntl(dirFd, F_FULLFSYNC) != 0 { _ = fsync(dirFd) }
                close(dirFd)
            }
            try removal.get()
            return snap
        }
    }

    /// Granular atomic row-level patch (upsert and delete) without transferring the entire bank.
    /// bank.json is the source of truth: the patch is applied to it, and the SQLite mirror is then
    /// brought to the same revision, so a mirror that missed an earlier write cannot lose rows and a
    /// missing SQLite file cannot fail a capture.
    public func patch(upsert: [Answer], deleteKeys: [String], baseRev: Int? = nil) throws -> SQLiteBankStore.PatchResult {
        try withLock(exclusive: true) {
            let current = try readUnlocked()
            if let base = baseRev, base != current.rev {
                throw SQLiteBankStore.StoreError.conflict(current.rev)
            }
            let (kept, droppedSecret) = SQLiteBankStore.screen(upsert)
            var bank = current.bank
            for key in deleteKeys { bank.answers[key] = nil }
            for a in kept { bank.answers[a.key] = a }
            // Rows the bank cannot hold are refused here; writing them would leave bank.json unreadable.
            let checked = try BankValidator.validate(bank)
            let next = Snapshot(rev: current.rev + 1, bank: checked.bank)
            try writeUnlocked(StoredFile(rev: next.rev, bank: next.bank))
            mirror(next)
            return SQLiteBankStore.PatchResult(rev: next.rev, droppedSecret: droppedSecret)
        }
    }

    /// Bring the SQLite mirror to the snapshot just written to bank.json (callers hold the lock).
    /// A failure leaves bank.json authoritative and is noted on stderr, with no bank content;
    /// the next write resyncs again, so it never fails the user's write.
    private func mirror(_ snapshot: Snapshot) {
        guard let sqlite else { return }
        do { try sqlite.resync(snapshot) } catch {
            FileHandle.standardError.write(Data("vani: bank.sqlite mirror not updated (\(error)); bank.json is unaffected\n".utf8))
        }
    }

    /// Move an unreadable bank aside (bank.corrupt-<time>.json) so the app can start fresh. Never deletes it.
    public func quarantineCorruptBank() throws -> URL? {
        try withLock(exclusive: true) {
            guard FileManager.default.fileExists(atPath: bankURL.path) else { return nil }
            do {
                _ = try readUnlocked()
                return nil
            } catch {
                let stamp = isoNow().replacingOccurrences(of: ":", with: "-")
                let dest = directory.appendingPathComponent("bank.corrupt-\(stamp).json")
                try FileManager.default.moveItem(at: bankURL, to: dest)
                let dirFd = open(directory.path, O_RDONLY | O_CLOEXEC)
                if dirFd >= 0 {
                    if fcntl(dirFd, F_FULLFSYNC) != 0 { _ = fsync(dirFd) }
                    close(dirFd)
                }
                return dest
            }
        }
    }

    public func log(_ entry: ActivityEntry) throws {
        let enc = JSONEncoder()
        enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        var line = try enc.encode(entry)
        line.append(0x0A)
        try withLock(exclusive: true) {
            try ensureDirectory()
            try appendRotating(line, to: activityURL, rotatedTo: directory.appendingPathComponent("activity.1.jsonl"),
                               maxBytes: maxActivityBytes)
        }
    }

    /// Append one line to url, first moving a file that the line would push past maxBytes to `old` (one
    /// previous generation, replaced). The file is created and kept mode 0600 and fsynced. The caller holds
    /// the lock for url and has made the directory.
    private func appendRotating(_ line: Data, to url: URL, rotatedTo old: URL, maxBytes: Int) throws {
        let fm = FileManager.default
        if let size = (try? fm.attributesOfItem(atPath: url.path)[.size] as? NSNumber)?.intValue,
           size + line.count > maxBytes {
            try? fm.removeItem(at: old)
            try fm.moveItem(at: url, to: old)
            _ = chmod(old.path, 0o600)
            let dirFd = open(directory.path, O_RDONLY | O_CLOEXEC)
            if dirFd >= 0 {
                if fcntl(dirFd, F_FULLFSYNC) != 0 { _ = fsync(dirFd) }
                close(dirFd)
            }
        }
        if !fm.fileExists(atPath: url.path) {
            guard fm.createFile(atPath: url.path, contents: nil, attributes: [.posixPermissions: 0o600]) else {
                throw BankError("cannot create \(url.lastPathComponent)")
            }
        }
        _ = chmod(url.path, 0o600)
        let h = try FileHandle(forWritingTo: url)
        defer { try? h.close() }
        try h.seekToEnd()
        try h.write(contentsOf: line)
        try? h.synchronize()
    }

    /// Fill reports (FillReports.swift) are kept in fill-reports.jsonl beside the bank, one line each, rotated
    /// to fill-reports.1.jsonl past maxBytes. Its own lock keeps a burst of reports from waiting on the bank.
    /// report and meta are what FillReports.validate and validateMeta returned. A symlink or any
    /// other non-regular file at the path is refused, never written through.
    public func logFillReport(report: [String: Any], meta: [String: Any], source: Source, now: Date = Date(),
                              maxBytes: Int = 2 * 1024 * 1024) throws {
        let line = try FillReports.line(report: report, meta: meta, source: source, now: now)
        let url = directory.appendingPathComponent("fill-reports.jsonl")
        try ensureDirectory()
        try withFileLock(directory.appendingPathComponent("fill-reports.lock"), exclusive: true, wait: lockWait,
                         what: "the fill report log") {
            // lstat, not PathProbe.leaf: that one follows a link to a regular file and calls it regular.
            var st = stat()
            if lstat(url.path, &st) == 0 {
                guard (st.st_mode & S_IFMT) == S_IFREG else {
                    throw BankError("\(url.lastPathComponent) is not a regular file")
                }
            } else if errno != ENOENT {
                throw BankError("cannot inspect \(url.lastPathComponent): \(String(cString: strerror(errno)))")
            }
            try appendRotating(line, to: url, rotatedTo: directory.appendingPathComponent("fill-reports.1.jsonl"),
                               maxBytes: maxBytes)
        }
    }

    /// Submit reports (SubmitReports.swift) are kept in submit-reports.jsonl beside the bank, one line each,
    /// rotated to submit-reports.1.jsonl past maxBytes. Its own lock keeps submission telemetry independent of
    /// bank.json and fill-reports.jsonl. A symlink or any other non-regular file at the path is refused.
    public func logSubmitReport(report: [String: Any], meta: [String: Any], source: Source, now: Date = Date(),
                                maxBytes: Int = 2 * 1024 * 1024) throws {
        let line = try SubmitReports.line(report: report, meta: meta, source: source, now: now)
        let url = directory.appendingPathComponent("submit-reports.jsonl")
        try ensureDirectory()
        try withFileLock(directory.appendingPathComponent("submit-reports.lock"), exclusive: true, wait: lockWait,
                         what: "the submit report log") {
            // lstat, not PathProbe.leaf: that one follows a link to a regular file and calls it regular.
            var st = stat()
            if lstat(url.path, &st) == 0 {
                guard (st.st_mode & S_IFMT) == S_IFREG else {
                    throw BankError("\(url.lastPathComponent) is not a regular file")
                }
            } else if errno != ENOENT {
                throw BankError("cannot inspect \(url.lastPathComponent): \(String(cString: strerror(errno)))")
            }
            try appendRotating(line, to: url, rotatedTo: directory.appendingPathComponent("submit-reports.1.jsonl"),
                               maxBytes: maxBytes)
        }
    }

    /// The newest activity entries first, at most `limit`. Malformed lines are skipped.
    /// A regular file over this store's cap is refused before it is read; a missing, dangling, or
    /// other non-regular file is skipped. An oversized file is never a partial log.
    public func recentActivity(limit: Int = 500) throws -> [ActivityEntry] {
        try withLock(exclusive: false) {
            let urls = [activityURL, directory.appendingPathComponent("activity.1.jsonl")]
            for url in urls {
                if case .regular(let bytes) = PathProbe.leaf(url), bytes > Int64(maxActivityBytes) {
                    throw BankError("activity log is larger than \(maxActivityBytes) bytes")
                }
            }
            let dec = JSONDecoder()
            var out: [ActivityEntry] = []
            for url in urls {
                guard case .regular = PathProbe.leaf(url) else { continue }
                guard let data = try? Data(contentsOf: url) else { continue }
                let lines = data.split(separator: 0x0A)
                for line in lines.reversed() {
                    if out.count >= limit { return out }
                    if let e = try? dec.decode(ActivityEntry.self, from: Data(line)) { out.append(e) }
                }
            }
            return out
        }
    }

    // MARK: - Unlocked primitives (callers hold the lock)

    private func readStoredFileUnlocked(at url: URL, what: String, emptyIfAbsent: Bool) throws -> Snapshot {
        // Size and type come from lstat (stat only to follow a symlink). The body is not read until
        // the file is a regular file within Limits.maxBankBytes, matching the validator's `>` check.
        switch PathProbe.leaf(url) {
        case .absent:
            if emptyIfAbsent { return Snapshot(rev: 0, bank: .empty) }
            throw BankError("\(what) is not available")
        case .danglingLink:
            throw BankError("\(what) is unreadable (a link to a missing file); it was left untouched")
        case .notRegular, .unavailable:
            throw BankError("\(what) is unreadable; it was left untouched")
        case .regular(let bytes) where bytes > Int64(Limits.maxBankBytes):
            throw BankError("\(what) is larger than \(Limits.maxBankBytes) bytes; it was left untouched")
        case .regular:
            break
        }
        let data: Data
        do { data = try Data(contentsOf: url) } catch let e as NSError
            where (e.domain == NSCocoaErrorDomain && e.code == CocoaError.fileReadNoSuchFile.rawValue)
                || (e.domain == NSPOSIXErrorDomain && e.code == Int(ENOENT)) {
            // Only a path that is truly absent is a bank never written. A dangling symlink answers
            // "no such file" too, but something is there: it is unreadable, and writing would replace it.
            guard PathProbe.isAbsent(url) else {
                throw BankError("\(what) is unreadable (a link to a missing file); it was left untouched")
            }
            if emptyIfAbsent { return Snapshot(rev: 0, bank: .empty) }
            throw BankError("\(what) is not available")
        }
        guard let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let rev = BankValidator.strictInt(obj["rev"]), rev >= 0,
              let rawBank = obj["bank"] else {
            throw BankError("\(what) is unreadable; it was left untouched")
        }
        let checked: BankValidator.Result
        do { checked = try BankValidator.validate(rawBank) } catch {
            throw BankError("\(what) is invalid (\(error)); it was left untouched")
        }
        return Snapshot(rev: rev, bank: checked.bank)
    }

    private func readUnlocked() throws -> Snapshot {
        try readStoredFileUnlocked(at: bankURL, what: "the stored answer bank", emptyIfAbsent: true)
    }

    private func writeFileUnlocked(_ file: StoredFile, to url: URL, what: String) throws {
        try ensureDirectory()
        let enc = JSONEncoder()
        enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        try atomicWrite(try enc.encode(file), to: url, what: what)
    }

    private func writeUnlocked(_ file: StoredFile) throws {
        try writeFileUnlocked(file, to: bankURL, what: "the answer bank")
    }

    private func ensureDirectory() throws {
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        _ = chmod(directory.path, 0o700)
    }

    private func withLock<T>(exclusive: Bool, _ body: () throws -> T) throws -> T {
        try ensureDirectory()
        return try withFileLock(lockURL, exclusive: exclusive, wait: lockWait, what: "the answer bank", body)
    }
}

// MARK: - Shared file primitives (the bank and the resume index)

/// Run body under an advisory flock on url, waiting at most `wait` seconds. The retry starts at
/// 1 ms, for the usual sub-millisecond write, and doubles to 64 ms, so a longer hold costs a few
/// wake-ups rather than one every 10 ms; no sleep runs past the deadline.
func withFileLock<T>(_ url: URL, exclusive: Bool, wait: TimeInterval, what: String, _ body: () throws -> T) throws -> T {
    let fd = open(url.path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
    if fd < 0 { throw BankError("cannot open the lock for \(what): \(String(cString: strerror(errno)))") }
    _ = fchmod(fd, 0o600)
    defer { close(fd) }
    let deadline = Date().addingTimeInterval(wait)
    var backoff: TimeInterval = 0.001
    while flock(fd, (exclusive ? LOCK_EX : LOCK_SH) | LOCK_NB) != 0 {
        if errno != EWOULDBLOCK && errno != EINTR {
            throw BankError("cannot lock \(what): \(String(cString: strerror(errno)))")
        }
        let left = deadline.timeIntervalSinceNow
        if left <= 0 { throw BankError("\(what) is locked by another process") }
        usleep(useconds_t(min(backoff, left) * 1_000_000))
        backoff = min(backoff * 2, 0.064)
    }
    defer { flock(fd, LOCK_UN) }
    return try body()
}

/// Write data beside dest (mode 0600), fsync it, rename it over dest, and fsync the parent directory,
/// so a reader never sees half a file and crashes cannot lose the rename.
func atomicWrite(_ data: Data, to dest: URL, what: String) throws {
    let directory = dest.deletingLastPathComponent()
    let tmp = directory.appendingPathComponent(".\(dest.lastPathComponent).\(UUID().uuidString).tmp")
    let fd = open(tmp.path, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0o600)
    if fd < 0 {
        throw BankError("cannot write \(what): \(String(cString: strerror(errno)))")
    }
    _ = fchmod(fd, 0o600)
    var writeErr: Int32 = 0
    let written = data.withUnsafeBytes { buf -> Int in
        guard let ptr = buf.baseAddress else { return 0 }
        var total = 0
        while total < data.count {
            let n = write(fd, ptr + total, data.count - total)
            if n < 0 {
                if errno == EINTR { continue }
                writeErr = errno
                return -1
            }
            total += n
        }
        return total
    }
    if written != data.count {
        close(fd)
        unlink(tmp.path)
        let errStr = writeErr != 0 ? String(cString: strerror(writeErr)) : "short write (\(written) of \(data.count) bytes)"
        throw BankError("cannot write \(what): \(errStr)")
    }
    if fcntl(fd, F_FULLFSYNC) != 0 && fsync(fd) != 0 {
        let err = errno
        close(fd)
        unlink(tmp.path)
        throw BankError("cannot sync \(what) temp file: \(String(cString: strerror(err)))")
    }
    if close(fd) != 0 {
        let err = errno
        unlink(tmp.path)
        throw BankError("cannot close \(what) temp file: \(String(cString: strerror(err)))")
    }
    if rename(tmp.path, dest.path) != 0 {
        let err = errno
        unlink(tmp.path)
        throw BankError("cannot replace \(what): \(String(cString: strerror(err)))")
    }
    let dirFd = open(directory.path, O_RDONLY | O_CLOEXEC)
    if dirFd >= 0 {
        if fcntl(dirFd, F_FULLFSYNC) != 0 {
            _ = fsync(dirFd)
        }
        close(dirFd)
    }
}
