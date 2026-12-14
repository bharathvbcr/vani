import Foundation
import SQLite3

private let SQLITE_TRANSIENT = unsafeBitCast(-1, to: sqlite3_destructor_type.self)

// SQLite-backed storage for the answer bank in the shared App Group container.
// Replaces monolithic JSON serialization with granular indexed lookups and
// row-level atomic mutations while preserving atomic CAS snapshot semantics.
// Uses Apple's built-in libsqlite3 (zero external dependencies).

public final class SQLiteBankStore: @unchecked Sendable {
    public let directory: URL
    public let databaseURL: URL
    private let busyTimeoutMs: Int32 = 5000
    private let lock = NSLock()
    private var db: OpaquePointer?
    private var statements = PreparedStatements()

    private struct PreparedStatements {
        var getRev: OpaquePointer?
        var setRev: OpaquePointer?
        var getIncomplete: OpaquePointer?
        var setIncomplete: OpaquePointer?
        var writeSettings: OpaquePointer?
        var insertAnswer: OpaquePointer?
        var deleteAnswer: OpaquePointer?
        var deleteLabels: OpaquePointer?
        var insertLabel: OpaquePointer?
        var deleteSignatures: OpaquePointer?
        var insertSignature: OpaquePointer?

        mutating func finalizeAll() {
            for stmt in [
                getRev, setRev, getIncomplete, setIncomplete, writeSettings,
                insertAnswer, deleteAnswer, deleteLabels, insertLabel,
                deleteSignatures, insertSignature,
            ] {
                if let stmt { sqlite3_finalize(stmt) }
            }
            getRev = nil
            setRev = nil
            getIncomplete = nil
            setIncomplete = nil
            writeSettings = nil
            insertAnswer = nil
            deleteAnswer = nil
            deleteLabels = nil
            insertLabel = nil
            deleteSignatures = nil
            insertSignature = nil
        }
    }

    /// Result of an incremental mirror delta against `bank.sqlite`.
    public enum DeltaResult: Equatable, Sendable {
        /// The mirror was at `expectedBaseRev` and is now at `targetRev`.
        case applied
        /// The mirror's stored revision did not match `expectedBaseRev` or had skipped rows;
        /// no rows were modified and the caller should run `resync`.
        case drifted(actualRev: Int)
    }

    public enum StoreError: Error, CustomStringConvertible {
        case openFailed(String)
        case executeFailed(String)
        case prepareFailed(String)
        case busy(String)
        case conflict(Int)
        case corrupt(String)

        public var description: String {
            switch self {
            case .openFailed(let msg): return "SQLite open failed: \(msg)"
            case .executeFailed(let msg): return "SQLite exec failed: \(msg)"
            case .prepareFailed(let msg): return "SQLite prepare failed: \(msg)"
            case .busy(let msg): return "SQLite busy: \(msg)"
            case .conflict(let rev): return "SQLite CAS conflict at rev \(rev)"
            case .corrupt(let msg): return "SQLite corrupt: \(msg)"
            }
        }
    }

    public init(directory: URL) throws {
        self.directory = directory
        self.databaseURL = directory.appendingPathComponent("bank.sqlite")
        try ensureDirectory()
        try initSchemaAndMigrate()
        tightenFilePermissions()
    }

    deinit {
        lock.lock()
        closeConnectionLocked()
        lock.unlock()
    }

    private func ensureDirectory() throws {
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        _ = chmod(directory.path, 0o700)
    }

    private func tightenFilePermissions() {
        for path in [databaseURL.path, databaseURL.path + "-wal", databaseURL.path + "-shm"] {
            _ = chmod(path, 0o600)
        }
    }

    // MARK: - SQLite Connection Helpers

    private func openConnection() throws -> OpaquePointer {
        try ensureDirectory()
        let fd = open(databaseURL.path, O_RDWR | O_CREAT | O_CLOEXEC, 0o600)
        if fd >= 0 {
            _ = fchmod(fd, 0o600)
            close(fd)
        }
        var handle: OpaquePointer?
        let flags = SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_FULLMUTEX
        if sqlite3_open_v2(databaseURL.path, &handle, flags, nil) != SQLITE_OK {
            let msg = handle.map { String(cString: sqlite3_errmsg($0)) } ?? "unknown error"
            if let handle { sqlite3_close(handle) }
            throw StoreError.openFailed(msg)
        }
        guard let handle else { throw StoreError.openFailed("nil database handle") }
        sqlite3_busy_timeout(handle, busyTimeoutMs)
        do {
            try execute("PRAGMA foreign_keys = ON; PRAGMA synchronous = NORMAL;", db: handle)
        } catch {
            sqlite3_close(handle)
            throw error
        }
        tightenFilePermissions()
        return handle
    }

    private func ensureConnectionLocked() throws -> OpaquePointer {
        if let handle = db {
            return handle
        }
        let handle = try openConnection()
        db = handle
        return handle
    }

    private func closeConnectionLocked() {
        statements.finalizeAll()
        if let handle = db {
            sqlite3_close(handle)
            db = nil
        }
    }

    /// Run `body` against the persistent SQLite connection while holding `lock`.
    /// On storage errors (anything other than a logical CAS conflict), the connection and its
    /// cached statements are closed so the next call reopens lazily from a clean handle.
    private func withConnection<T>(_ body: (OpaquePointer) throws -> T) throws -> T {
        lock.lock()
        defer { lock.unlock() }
        let handle = try ensureConnectionLocked()
        do {
            return try body(handle)
        } catch {
            if case StoreError.conflict = error {
                throw error
            }
            closeConnectionLocked()
            throw error
        }
    }

    /// Test helper to drop the cached connection without deleting the database file,
    /// verifying lazy reconnection on the next operation.
    func closeConnectionForTesting() {
        lock.lock()
        closeConnectionLocked()
        lock.unlock()
    }

    private func cachedStatement(
        _ slot: WritableKeyPath<PreparedStatements, OpaquePointer?>,
        sql: String,
        db: OpaquePointer
    ) throws -> OpaquePointer {
        if let existing = statements[keyPath: slot] {
            sqlite3_reset(existing)
            sqlite3_clear_bindings(existing)
            return existing
        }
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK, let stmt else {
            throw StoreError.prepareFailed("prepare failed: \(String(cString: sqlite3_errmsg(db)))")
        }
        statements[keyPath: slot] = stmt
        return stmt
    }

    private func execute(_ sql: String, db: OpaquePointer) throws {
        var err: UnsafeMutablePointer<CChar>?
        if sqlite3_exec(db, sql, nil, nil, &err) != SQLITE_OK {
            let msg = err.map { String(cString: $0) } ?? String(cString: sqlite3_errmsg(db))
            sqlite3_free(err)
            throw StoreError.executeFailed(msg)
        }
    }

    // MARK: - Schema Initialization & Migration

    private func initSchemaAndMigrate() throws {
        try withConnection { db in
            try execute("""
                PRAGMA journal_mode = WAL;
                PRAGMA synchronous = NORMAL;
                PRAGMA foreign_keys = ON;

                CREATE TABLE IF NOT EXISTS meta (
                    key TEXT PRIMARY KEY,
                    value TEXT NOT NULL
                );

                CREATE TABLE IF NOT EXISTS settings (
                    key TEXT PRIMARY KEY,
                    value TEXT NOT NULL
                );

                CREATE TABLE IF NOT EXISTS answers (
                    key TEXT PRIMARY KEY,
                    kind TEXT NOT NULL,
                    value_json TEXT NOT NULL,
                    sensitivity TEXT NOT NULL,
                    uses INTEGER NOT NULL DEFAULT 0,
                    fills INTEGER NOT NULL DEFAULT 0,
                    updated_at TEXT NOT NULL,
                    review INTEGER NOT NULL DEFAULT 0
                );

                CREATE TABLE IF NOT EXISTS labels (
                    answer_key TEXT NOT NULL REFERENCES answers(key) ON DELETE CASCADE,
                    label TEXT NOT NULL,
                    PRIMARY KEY (answer_key, label)
                );

                CREATE TABLE IF NOT EXISTS signatures (
                    answer_key TEXT NOT NULL REFERENCES answers(key) ON DELETE CASCADE,
                    signature TEXT NOT NULL,
                    PRIMARY KEY (answer_key, signature)
                );

                CREATE INDEX IF NOT EXISTS idx_labels_label ON labels(label);
                CREATE INDEX IF NOT EXISTS idx_signatures_sig ON signatures(signature);
                CREATE INDEX IF NOT EXISTS idx_answers_updated ON answers(updated_at DESC);
            """, db: db)

            // Initialize revision in meta if not present
            try execute("INSERT OR IGNORE INTO meta (key, value) VALUES ('rev', '0');", db: db)

            // Check if migration from bank.json is needed
            let jsonURL = directory.appendingPathComponent("bank.json")
            let count = try rowCount(table: "answers", db: db)
            if count == 0 && FileManager.default.fileExists(atPath: jsonURL.path) {
                try migrateFromJSON(url: jsonURL, db: db)
            }
            tightenFilePermissions()
        }
    }

    private func rowCount(table: String, db: OpaquePointer) throws -> Int {
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, "SELECT COUNT(*) FROM \(table);", -1, &stmt, nil) == SQLITE_OK else {
            throw StoreError.prepareFailed("rowCount prepare failed")
        }
        defer { sqlite3_finalize(stmt) }
        if sqlite3_step(stmt) == SQLITE_ROW {
            return Int(sqlite3_column_int(stmt, 0))
        }
        return 0
    }

    private func migrateFromJSON(url: URL, db: OpaquePointer) throws {
        switch PathProbe.leaf(url) {
        case .regular(let bytes) where bytes > Int64(Limits.maxBankBytes):
            throw BankError("bank file is larger than \(Limits.maxBankBytes) bytes")
        case .regular:
            break
        case .absent, .danglingLink, .notRegular, .unavailable:
            return
        }
        guard let data = try? Data(contentsOf: url),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let validated = try? BankValidator.validate(obj["bank"] ?? obj) else {
            return
        }
        // An absent rev is a bare bank (1); a present one that is not an integer is not migrated.
        let rev: Int
        if let raw = obj["rev"] {
            guard let n = BankValidator.strictInt(raw), n >= 0 else { return }
            rev = n
        } else {
            rev = 1
        }
        try execute("BEGIN IMMEDIATE TRANSACTION;", db: db)
        do {
            try setRevision(rev, db: db)
            try writeSettings(validated.bank.settings, db: db)
            // validate already stored 0 for a counter past Int32.max, but the file still has the raw
            // number until the next save. Inserting that 0 would claim the mirror matches the file.
            // Skip the row and say so; a later save writes the zeroed bank and mirrors it.
            let rawAnswers = rawAnswerMap(obj)
            var skippedAny = false
            for (key, answer) in validated.bank.answers {
                if mirrorCounterOverflows(rawAnswers[key]) {
                    noteMirrorCounterSkipped()
                    skippedAny = true
                    continue
                }
                if !(try insertOrReplaceAnswer(answer, db: db, clearChildren: false)) {
                    skippedAny = true
                }
            }
            try setIncomplete(skippedAny, db: db)
            try execute("COMMIT;", db: db)
        } catch {
            try? execute("ROLLBACK;", db: db)
            throw error
        }
    }

    private func rawAnswerMap(_ obj: [String: Any]) -> [String: Any] {
        let bank = (obj["bank"] as? [String: Any]) ?? obj
        return bank["answers"] as? [String: Any] ?? [:]
    }

    private func mirrorCounterOverflows(_ raw: Any?) -> Bool {
        guard let row = raw as? [String: Any] else { return false }
        return BankValidator.exceedsMirrorCounter(row["uses"]) || BankValidator.exceedsMirrorCounter(row["fills"])
    }

    /// Fixed text only: no answer key, value, or counter. A trap cannot be caught after the JSON write.
    private func noteMirrorCounterSkipped() {
        FileHandle.standardError.write(Data("vani: bank.sqlite mirror skipped a row whose counter does not fit; bank.json is unaffected\n".utf8))
    }

    // MARK: - Revision & Meta Management

    public func currentRevision() throws -> Int {
        try withConnection { db in
            try getRevision(db: db)
        }
    }

    private func getRevision(db: OpaquePointer) throws -> Int {
        let stmt = try cachedStatement(\.getRev, sql: "SELECT value FROM meta WHERE key = 'rev';", db: db)
        defer { sqlite3_reset(stmt) }
        if sqlite3_step(stmt) == SQLITE_ROW, let text = sqlite3_column_text(stmt, 0) {
            return Int(String(cString: text)) ?? 0
        }
        return 0
    }

    private func setRevision(_ rev: Int, db: OpaquePointer) throws {
        let stmt = try cachedStatement(\.setRev, sql: "INSERT OR REPLACE INTO meta (key, value) VALUES ('rev', ?);", db: db)
        defer {
            sqlite3_reset(stmt)
            sqlite3_clear_bindings(stmt)
        }
        sqlite3_bind_text(stmt, 1, String(rev), -1, SQLITE_TRANSIENT)
        guard sqlite3_step(stmt) == SQLITE_DONE else {
            throw StoreError.executeFailed("setRevision failed: \(String(cString: sqlite3_errmsg(db)))")
        }
    }

    private func isIncomplete(db: OpaquePointer) throws -> Bool {
        let stmt = try cachedStatement(\.getIncomplete, sql: "SELECT value FROM meta WHERE key = 'incomplete';", db: db)
        defer { sqlite3_reset(stmt) }
        if sqlite3_step(stmt) == SQLITE_ROW, let text = sqlite3_column_text(stmt, 0) {
            return String(cString: text) == "1"
        }
        return false
    }

    private func setIncomplete(_ incomplete: Bool, db: OpaquePointer) throws {
        let stmt = try cachedStatement(\.setIncomplete, sql: "INSERT OR REPLACE INTO meta (key, value) VALUES ('incomplete', ?);", db: db)
        defer {
            sqlite3_reset(stmt)
            sqlite3_clear_bindings(stmt)
        }
        sqlite3_bind_text(stmt, 1, incomplete ? "1" : "0", -1, SQLITE_TRANSIENT)
        guard sqlite3_step(stmt) == SQLITE_DONE else {
            throw StoreError.executeFailed("setIncomplete failed: \(String(cString: sqlite3_errmsg(db)))")
        }
    }

    private func bumpRevision(db: OpaquePointer) throws -> Int {
        let rev = try getRevision(db: db) + 1
        try setRevision(rev, db: db)
        return rev
    }

    // MARK: - Settings

    private func writeSettings(_ settings: Settings, db: OpaquePointer) throws {
        let captureVal = settings.captureSelfId ? "1" : "0"
        let hostsJSON = (try? JSONSerialization.data(withJSONObject: settings.disabledHosts)).flatMap { String(data: $0, encoding: .utf8) } ?? "[]"

        let sql = "INSERT OR REPLACE INTO settings (key, value) VALUES ('captureSelfId', ?), ('disabledHosts', ?);"
        let stmt = try cachedStatement(\.writeSettings, sql: sql, db: db)
        defer {
            sqlite3_reset(stmt)
            sqlite3_clear_bindings(stmt)
        }
        sqlite3_bind_text(stmt, 1, captureVal, -1, SQLITE_TRANSIENT)
        sqlite3_bind_text(stmt, 2, hostsJSON, -1, SQLITE_TRANSIENT)
        if sqlite3_step(stmt) != SQLITE_DONE {
            throw StoreError.executeFailed("writeSettings failed: \(String(cString: sqlite3_errmsg(db)))")
        }
    }

    private func readSettings(db: OpaquePointer) -> Settings {
        var capture = false
        var disabled: [String] = []
        var stmt: OpaquePointer?
        if sqlite3_prepare_v2(db, "SELECT key, value FROM settings;", -1, &stmt, nil) == SQLITE_OK {
            defer { sqlite3_finalize(stmt) }
            while sqlite3_step(stmt) == SQLITE_ROW {
                guard let k = sqlite3_column_text(stmt, 0), let v = sqlite3_column_text(stmt, 1) else { continue }
                let key = String(cString: k)
                let val = String(cString: v)
                if key == "captureSelfId" {
                    capture = val == "1"
                } else if key == "disabledHosts", let data = val.data(using: .utf8),
                          let arr = try? JSONSerialization.jsonObject(with: data) as? [String] {
                    disabled = arr
                }
            }
        }
        return Settings(captureSelfId: capture, disabledHosts: disabled)
    }

    // MARK: - Answer Operations

    @discardableResult
    private func insertOrReplaceAnswer(_ a: Answer, db: OpaquePointer, clearChildren: Bool = true) throws -> Bool {
        // Int32(_:) traps when the value does not fit, and a trap is not a thrown error.
        // sqlite3_bind_int must not be called with a value outside Int32. Skip the row.
        guard let uses = Int32(exactly: a.uses), let fills = Int32(exactly: a.fills) else {
            noteMirrorCounterSkipped()
            return false
        }

        let valData = try JSONSerialization.data(withJSONObject: a.value)
        let valStr = String(decoding: valData, as: UTF8.self)

        let sql = """
            INSERT OR REPLACE INTO answers (key, kind, value_json, sensitivity, uses, fills, updated_at, review)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?);
        """
        let stmt = try cachedStatement(\.insertAnswer, sql: sql, db: db)
        defer {
            sqlite3_reset(stmt)
            sqlite3_clear_bindings(stmt)
        }

        sqlite3_bind_text(stmt, 1, a.key, -1, SQLITE_TRANSIENT)
        sqlite3_bind_text(stmt, 2, a.kind.rawValue, -1, SQLITE_TRANSIENT)
        sqlite3_bind_text(stmt, 3, valStr, -1, SQLITE_TRANSIENT)
        sqlite3_bind_text(stmt, 4, a.sensitivity.rawValue, -1, SQLITE_TRANSIENT)
        sqlite3_bind_int(stmt, 5, uses)
        sqlite3_bind_int(stmt, 6, fills)
        sqlite3_bind_text(stmt, 7, a.updatedAt, -1, SQLITE_TRANSIENT)
        sqlite3_bind_int(stmt, 8, a.review ? 1 : 0)

        guard sqlite3_step(stmt) == SQLITE_DONE else {
            throw StoreError.executeFailed("insertAnswer step failed: \(String(cString: sqlite3_errmsg(db)))")
        }

        // Labels
        if clearChildren {
            let delLblStmt = try cachedStatement(\.deleteLabels, sql: "DELETE FROM labels WHERE answer_key = ?;", db: db)
            defer {
                sqlite3_reset(delLblStmt)
                sqlite3_clear_bindings(delLblStmt)
            }
            sqlite3_bind_text(delLblStmt, 1, a.key, -1, SQLITE_TRANSIENT)
            guard sqlite3_step(delLblStmt) == SQLITE_DONE else {
                throw StoreError.executeFailed("deleteLabels step failed: \(String(cString: sqlite3_errmsg(db)))")
            }
        }
        if !a.labels.isEmpty {
            let lblStmt = try cachedStatement(\.insertLabel, sql: "INSERT OR IGNORE INTO labels (answer_key, label) VALUES (?, ?);", db: db)
            defer {
                sqlite3_reset(lblStmt)
                sqlite3_clear_bindings(lblStmt)
            }
            for label in a.labels {
                sqlite3_bind_text(lblStmt, 1, a.key, -1, SQLITE_TRANSIENT)
                sqlite3_bind_text(lblStmt, 2, label, -1, SQLITE_TRANSIENT)
                guard sqlite3_step(lblStmt) == SQLITE_DONE else {
                    throw StoreError.executeFailed("insertLabel step failed: \(String(cString: sqlite3_errmsg(db)))")
                }
                sqlite3_reset(lblStmt)
                sqlite3_clear_bindings(lblStmt)
            }
        }

        // Signatures
        if clearChildren {
            let delSigStmt = try cachedStatement(\.deleteSignatures, sql: "DELETE FROM signatures WHERE answer_key = ?;", db: db)
            defer {
                sqlite3_reset(delSigStmt)
                sqlite3_clear_bindings(delSigStmt)
            }
            sqlite3_bind_text(delSigStmt, 1, a.key, -1, SQLITE_TRANSIENT)
            guard sqlite3_step(delSigStmt) == SQLITE_DONE else {
                throw StoreError.executeFailed("deleteSignatures step failed: \(String(cString: sqlite3_errmsg(db)))")
            }
        }
        if !a.signatures.isEmpty {
            let sigStmt = try cachedStatement(\.insertSignature, sql: "INSERT OR IGNORE INTO signatures (answer_key, signature) VALUES (?, ?);", db: db)
            defer {
                sqlite3_reset(sigStmt)
                sqlite3_clear_bindings(sigStmt)
            }
            for sig in a.signatures {
                sqlite3_bind_text(sigStmt, 1, a.key, -1, SQLITE_TRANSIENT)
                sqlite3_bind_text(sigStmt, 2, sig, -1, SQLITE_TRANSIENT)
                guard sqlite3_step(sigStmt) == SQLITE_DONE else {
                    throw StoreError.executeFailed("insertSignature step failed: \(String(cString: sqlite3_errmsg(db)))")
                }
                sqlite3_reset(sigStmt)
                sqlite3_clear_bindings(sigStmt)
            }
        }
        return true
    }

    private func deleteAnswer(key: String, db: OpaquePointer) throws {
        let ansStmt = try cachedStatement(\.deleteAnswer, sql: "DELETE FROM answers WHERE key = ?;", db: db)
        defer {
            sqlite3_reset(ansStmt)
            sqlite3_clear_bindings(ansStmt)
        }
        sqlite3_bind_text(ansStmt, 1, key, -1, SQLITE_TRANSIENT)
        guard sqlite3_step(ansStmt) == SQLITE_DONE else {
            throw StoreError.executeFailed("deleteAnswer step failed: \(String(cString: sqlite3_errmsg(db)))")
        }

        let lblStmt = try cachedStatement(\.deleteLabels, sql: "DELETE FROM labels WHERE answer_key = ?;", db: db)
        defer {
            sqlite3_reset(lblStmt)
            sqlite3_clear_bindings(lblStmt)
        }
        sqlite3_bind_text(lblStmt, 1, key, -1, SQLITE_TRANSIENT)
        guard sqlite3_step(lblStmt) == SQLITE_DONE else {
            throw StoreError.executeFailed("deleteLabels step failed: \(String(cString: sqlite3_errmsg(db)))")
        }

        let sigStmt = try cachedStatement(\.deleteSignatures, sql: "DELETE FROM signatures WHERE answer_key = ?;", db: db)
        defer {
            sqlite3_reset(sigStmt)
            sqlite3_clear_bindings(sigStmt)
        }
        sqlite3_bind_text(sigStmt, 1, key, -1, SQLITE_TRANSIENT)
        guard sqlite3_step(sigStmt) == SQLITE_DONE else {
            throw StoreError.executeFailed("deleteSignatures step failed: \(String(cString: sqlite3_errmsg(db)))")
        }
    }

    private func loadAnswersMap(db: OpaquePointer) throws -> [String: Answer] {
        var answers: [String: Answer] = [:]
        let sql = "SELECT key, kind, value_json, sensitivity, uses, fills, updated_at, review FROM answers;"
        var stmt: OpaquePointer?
        guard sqlite3_prepare_v2(db, sql, -1, &stmt, nil) == SQLITE_OK else {
            throw StoreError.prepareFailed("loadAnswers prepare failed")
        }
        defer { sqlite3_finalize(stmt) }
        while sqlite3_step(stmt) == SQLITE_ROW {
            guard let k = sqlite3_column_text(stmt, 0),
                  let kindStr = sqlite3_column_text(stmt, 1),
                  let valStr = sqlite3_column_text(stmt, 2),
                  let sensStr = sqlite3_column_text(stmt, 3),
                  let updatedStr = sqlite3_column_text(stmt, 6) else { continue }

            let key = String(cString: k)
            let kind = FieldKind(rawValue: String(cString: kindStr)) ?? .text
            let valData = Data(String(cString: valStr).utf8)
            let value = (try? JSONSerialization.jsonObject(with: valData) as? [String]) ?? []
            let sensitivity = Sensitivity(rawValue: String(cString: sensStr)) ?? .standard
            let uses = Int(sqlite3_column_int(stmt, 4))
            let fills = Int(sqlite3_column_int(stmt, 5))
            let updatedAt = String(cString: updatedStr)
            let review = sqlite3_column_int(stmt, 7) == 1

            answers[key] = Answer(
                key: key,
                labels: [],
                kind: kind,
                value: value,
                sensitivity: sensitivity,
                signatures: [],
                uses: uses,
                fills: fills,
                updatedAt: updatedAt,
                review: review
            )
        }

        // Attach labels
        var lblStmt: OpaquePointer?
        if sqlite3_prepare_v2(db, "SELECT answer_key, label FROM labels ORDER BY rowid ASC;", -1, &lblStmt, nil) == SQLITE_OK {
            defer { sqlite3_finalize(lblStmt) }
            while sqlite3_step(lblStmt) == SQLITE_ROW {
                if let k = sqlite3_column_text(lblStmt, 0), let l = sqlite3_column_text(lblStmt, 1) {
                    let key = String(cString: k)
                    let label = String(cString: l)
                    answers[key]?.labels.append(label)
                }
            }
        }

        // Attach signatures
        var sigStmt: OpaquePointer?
        if sqlite3_prepare_v2(db, "SELECT answer_key, signature FROM signatures ORDER BY rowid ASC;", -1, &sigStmt, nil) == SQLITE_OK {
            defer { sqlite3_finalize(sigStmt) }
            while sqlite3_step(sigStmt) == SQLITE_ROW {
                if let k = sqlite3_column_text(sigStmt, 0), let s = sqlite3_column_text(sigStmt, 1) {
                    let key = String(cString: k)
                    let sig = String(cString: s)
                    answers[key]?.signatures.append(sig)
                }
            }
        }

        return answers
    }

    // MARK: - Public Read / Snapshot API (CAS & Backward Compatibility)

    public func read() throws -> Snapshot {
        try withConnection { db in
            let rev = try getRevision(db: db)
            let settings = readSettings(db: db)
            let answers = try loadAnswersMap(db: db)
            return Snapshot(rev: rev, bank: Bank(answers: answers, settings: settings))
        }
    }

    public func put(baseRev: Int, bank raw: Any) throws -> PutResult {
        let checked = try BankValidator.validate(raw)
        return try withConnection { db in
            try execute("BEGIN IMMEDIATE TRANSACTION;", db: db)
            do {
                let currentRev = try getRevision(db: db)
                if currentRev != baseRev {
                    let currentSnap = Snapshot(rev: currentRev, bank: Bank(answers: try loadAnswersMap(db: db), settings: readSettings(db: db)))
                    try execute("ROLLBACK;", db: db)
                    return .conflict(currentSnap)
                }

                try execute("DELETE FROM labels;", db: db)
                try execute("DELETE FROM signatures;", db: db)
                try execute("DELETE FROM answers;", db: db)

                try writeSettings(checked.bank.settings, db: db)
                var skippedAny = false
                for (_, answer) in checked.bank.answers {
                    if !(try insertOrReplaceAnswer(answer, db: db, clearChildren: false)) {
                        skippedAny = true
                    }
                }
                try setIncomplete(skippedAny, db: db)

                let nextRev = try bumpRevision(db: db)
                try execute("COMMIT;", db: db)
                tightenFilePermissions()
                return .stored(rev: nextRev, droppedSecret: checked.droppedSecret)
            } catch {
                try? execute("ROLLBACK;", db: db)
                throw error
            }
        }
    }

    /// Replace every row with the snapshot and set the revision to the snapshot's, in one transaction.
    /// This is how the mirror is brought back in line with bank.json; `put` is a compare-and-swap
    /// and would refuse exactly when the mirror has drifted.
    public func resync(_ snapshot: Snapshot) throws {
        try withConnection { db in
            try execute("BEGIN IMMEDIATE TRANSACTION;", db: db)
            do {
                try execute("DELETE FROM labels;", db: db)
                try execute("DELETE FROM signatures;", db: db)
                try execute("DELETE FROM answers;", db: db)
                try writeSettings(snapshot.bank.settings, db: db)
                var skippedAny = false
                for (_, answer) in snapshot.bank.answers {
                    if !(try insertOrReplaceAnswer(answer, db: db, clearChildren: false)) {
                        skippedAny = true
                    }
                }
                try setIncomplete(skippedAny, db: db)
                try setRevision(snapshot.rev, db: db)
                try execute("COMMIT;", db: db)
                tightenFilePermissions()
            } catch {
                try? execute("ROLLBACK;", db: db)
                throw error
            }
        }
    }

    /// Apply an incremental delta (upserts, deletes, and optional settings update) in a single
    /// `BEGIN IMMEDIATE` transaction when the mirror is at `expectedBaseRev` and has no skipped rows.
    /// Returns `.drifted(actualRev:)` without modifying any rows if the mirror has drifted or is
    /// incomplete, signaling the caller to heal via `resync`.
    @discardableResult
    public func applyDelta(
        upsert: [Answer],
        deleteKeys: [String],
        settings: Settings? = nil,
        expectedBaseRev: Int,
        targetRev: Int
    ) throws -> DeltaResult {
        try withConnection { db in
            try execute("BEGIN IMMEDIATE TRANSACTION;", db: db)
            do {
                let actualRev = try getRevision(db: db)
                if actualRev != expectedBaseRev || (try isIncomplete(db: db)) {
                    try execute("ROLLBACK;", db: db)
                    return .drifted(actualRev: actualRev)
                }

                for key in deleteKeys {
                    try deleteAnswer(key: key, db: db)
                }
                var skippedAny = false
                for answer in upsert {
                    if !(try insertOrReplaceAnswer(answer, db: db, clearChildren: true)) {
                        skippedAny = true
                    }
                }
                if skippedAny {
                    try setIncomplete(true, db: db)
                }
                if let settings {
                    try writeSettings(settings, db: db)
                }
                try setRevision(targetRev, db: db)
                try execute("COMMIT;", db: db)
                tightenFilePermissions()
                return .applied
            } catch {
                try? execute("ROLLBACK;", db: db)
                throw error
            }
        }
    }

    // MARK: - Granular Patch API (Row-Level Delta Updates)

    /// The rule for rows arriving in a patch: a secret row is dropped and counted; the rest keep the
    /// classifier's sensitivity. One owner, so the SQLite and bank.json paths cannot drift apart.
    static func screen(_ upsert: [Answer]) -> (kept: [Answer], droppedSecret: Int) {
        var kept: [Answer] = []
        var droppedSecret = 0
        for a in upsert {
            let sens = Classifier.classify(kind: a.kind, label: ([a.key] + a.labels).joined(separator: " "), name: "", autocomplete: "")
            if sens == .secret {
                droppedSecret += 1
                continue
            }
            var clean = a
            clean.sensitivity = sens
            kept.append(clean)
        }
        return (kept, droppedSecret)
    }

    public struct PatchResult: Equatable, Sendable {
        public let rev: Int
        public let droppedSecret: Int
    }

    public func patch(upsert: [Answer], deleteKeys: [String], baseRev: Int? = nil) throws -> PatchResult {
        let (validAnswers, droppedSecret) = Self.screen(upsert)
        return try withConnection { db in
            try execute("BEGIN IMMEDIATE TRANSACTION;", db: db)
            do {
                let currentRev = try getRevision(db: db)
                if let base = baseRev, base != currentRev {
                    try execute("ROLLBACK;", db: db)
                    throw StoreError.conflict(currentRev)
                }

                for key in deleteKeys {
                    try deleteAnswer(key: key, db: db)
                }
                var skippedAny = false
                for ans in validAnswers {
                    if !(try insertOrReplaceAnswer(ans, db: db, clearChildren: true)) {
                        skippedAny = true
                    }
                }
                if skippedAny {
                    try setIncomplete(true, db: db)
                }

                let nextRev = try bumpRevision(db: db)
                try execute("COMMIT;", db: db)
                tightenFilePermissions()
                return PatchResult(rev: nextRev, droppedSecret: droppedSecret)
            } catch {
                try? execute("ROLLBACK;", db: db)
                throw error
            }
        }
    }
}
