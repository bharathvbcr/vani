import Foundation

// The browser extension's two Jobs ops, `jobFind` and `jobMark` (NativeProtocol).
// "Which tracked job is this page?" is a read that may run on every submit;
// "mark it Applied" is a write that only follows the user's click. They are
// separate ops so that the extension cannot mark a job as a side effect of
// finding one, and `jobMark` can set nothing but Applied.
//
// A page URL is untrusted text from the browser. It is checked here before
// any process starts, then handed to `vani jobs find --url URL` as one
// argument (no shell is involved), and vani parses it again. It is never
// fetched.

/// The note `vani jobs find` attaches when other postings at the page's company were
/// applied to lately (internal/jobview.RepeatApplyNote). A note only: the extension
/// shows it beside the page and never blocks anything on it.
public struct RepeatApply: Codable, Equatable, Sendable {
    public var count: Int
    public var windowDays: Int
    public var latestKey: String
    public var latestTitle: String
    public var latestAt: String
    /// The display sentence, worded by vani.
    public var text: String

    enum CodingKeys: String, CodingKey {
        case count, text
        case windowDays = "window_days"
        case latestKey = "latest_key"
        case latestTitle = "latest_title"
        case latestAt = "latest_at"
    }

    /// The note as a JSON object, for the native host to hand the extension unchanged.
    public var jsonObject: [String: Any]? {
        guard let data = try? JSONEncoder().encode(self) else { return nil }
        return (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
    }
}

/// The note `vani jobs list|show --json` attaches when a posting is likely an earlier role at the same
/// company relisted under a new key (internal/jobview.RepostNote). A note only; nothing is dropped.
public struct RepostNote: Codable, Equatable, Sendable {
    public var ofKey: String
    public var title: String
    public var firstSeen: String
    /// The display sentence, worded by vani.
    public var text: String

    enum CodingKeys: String, CodingKey {
        case title, text
        case ofKey = "of_key"
        case firstSeen = "first_seen"
    }
}

/// `vani jobs find --json` (cmd/vani/jobsfind.go).
public struct JobMatch: Codable, Equatable, Sendable {
    public struct Ref: Codable, Equatable, Sendable {
        public var key: String
        public var company: String
        public var title: String
        public var status: String
        public var closed: Bool?
        /// Lenient (`Lenient`): a mark this app does not know reads as nil and never fails the find.
        public var mark: JobMark? {
            get { markWire?.value }
            set { markWire = newValue.map { Lenient($0) } }
        }
        var markWire: Lenient<JobMark>?
        /// `url` or `apply_url`: which stored link the page matched.
        public var matchedOn: String
        /// Vani's versioned row (JobRow); nil from a vani older than the contract.
        public var row: JobRow?
        /// Other postings at this company were applied to lately; nil from a vani that does not say.
        public var repeatApply: RepeatApply?
        /// One line about the posting's application form, sent only when it has a flagged question
        /// (`apply_form_note`, worded by vani). A note only. Nil from a vani that does not say, and
        /// lenient: a value that is not a string reads as nil and never fails the find.
        public var applyFormNote: String? {
            get { applyFormNoteWire?.value }
            set { applyFormNoteWire = newValue.map { Lenient($0) } }
        }
        var applyFormNoteWire: Lenient<String>?

        /// Equal by what the accessors read: an unknown, an empty and an absent mark are all no mark.
        public static func == (l: Ref, r: Ref) -> Bool {
            l.key == r.key && l.company == r.company && l.title == r.title && l.status == r.status
                && l.closed == r.closed && l.mark == r.mark && l.matchedOn == r.matchedOn && l.row == r.row
                && l.repeatApply == r.repeatApply && l.applyFormNote == r.applyFormNote
        }

        enum CodingKeys: String, CodingKey {
            case key, company, title, status, closed, row
            case markWire = "mark"
            case matchedOn = "matched_on"
            case repeatApply = "repeat_apply"
            case applyFormNoteWire = "apply_form_note"
        }
    }

    /// The page as compared: scheme, host and path.
    public var url: String
    public var matches: Int
    /// More than one posting claims the page, so none is offered.
    public var ambiguous: Bool?
    public var job: Ref?
    /// Set by `vani jobs find --legacy-workday` when the ledger holds exactly one matching Workday requisition.
    public var postingKey: String?
    public var torn: Bool?
    public var ledger: String?
    public var records: Int?

    enum CodingKeys: String, CodingKey {
        case url, matches, ambiguous, job, torn, ledger, records
        case postingKey = "posting_key"
    }

    public init(url: String, matches: Int, ambiguous: Bool? = nil, job: Ref? = nil,
                postingKey: String? = nil, torn: Bool? = nil, ledger: String? = nil, records: Int? = nil) {
        self.url = url
        self.matches = matches
        self.ambiguous = ambiguous
        self.job = job
        self.postingKey = postingKey
        self.torn = torn
        self.ledger = ledger
        self.records = records
    }

    /// What a browser is told: the job to ask about, or that there is none. The
    /// ledger path and record count stay on this side.
    public var asJSONObject: [String: Any] {
        var out: [String: Any] = ["found": job != nil, "url": url, "matches": matches]
        if ambiguous == true { out["ambiguous"] = true }
        if let job {
            var j: [String: Any] = ["key": job.key, "company": job.company, "title": job.title, "status": job.status, "matchedOn": job.matchedOn]
            if job.closed == true { j["closed"] = true }
            if let mark = job.mark { j["mark"] = mark.rawValue }
            if let row = job.row?.jsonObject { j["row"] = row }
            if let repeatApply = job.repeatApply?.jsonObject { j["repeatApply"] = repeatApply }
            if let note = job.applyFormNote, !note.isEmpty { j["applyFormNote"] = note }
            out["job"] = j
        }
        return out
    }
}

/// What NativeProtocol needs from the Jobs side; JobsClient in production.
public protocol JobsBackend: Sendable {
    func find(url: String) throws -> JobMatch
    func markApplied(key: String) throws
    /// `vani jobs ingest --json`: queue scraped jobs (JobIngest). `payload` is the checked
    /// request JSON; the reply is vani's JSON, unchanged.
    func ingest(payload: Data) throws -> Data
}

/// A backend that answers every call with one error: what stands in when the settings that say
/// where `vani jobs` keeps its state could not be read.
struct RefusingJobsBackend: JobsBackend {
    let error: BankError
    func find(url: String) throws -> JobMatch { throw error }
    func markApplied(key: String) throws { throw error }
    func ingest(payload: Data) throws -> Data { throw error }
}

/// Read-only ledger lookup used by `LegacyWorkdayMigration` to verify whether a pre-#366
/// Workday legacy key maps to a single requisition in the local job ledger.
public protocol LegacyWorkdayLedgerLookup: Sendable {
    func findLegacyWorkday(url: String) throws -> JobMatch
}

extension JobsClient: LegacyWorkdayLedgerLookup {
    /// `vani jobs find --json --legacy-workday --url URL`. Uses resident serve when available.
    public func findLegacyWorkday(url: String) throws -> JobMatch {
        let args = ["jobs", "find", "--json", "--legacy-workday", "--url", url]
        guard let serve else { return try call(args) }
        let name = "vani jobs find"
        let deadline = Date().addingTimeInterval(timeout)
        if let answer = try serve.find(args: ["--legacy-workday", "--url", url], timeout: timeout) {
            return try Self.decode(answer, name: name, maxOutputBytes: Self.maxOutputBytes)
        }
        let left = deadline.timeIntervalSinceNow
        guard left >= Self.findCommandReserve else { throw BankError("\(name) did not finish within \(Int(timeout)) s") }
        return try command(args, timeout: left)
    }
}

extension JobsClient: JobsBackend {
    /// The least time left in which a find still runs the command when serve will not answer it:
    /// the one-shot `vani jobs find` takes 2-3 s, so with less it would only be cut off, having
    /// loaded the ledger beside serve for nothing.
    public static let findCommandReserve: TimeInterval = 2

    /// `vani jobs find --json --url URL`. With a resident serve, the whole find, serve's start
    /// included, shares this client's one timeout: it waits for a serve that is starting rather than
    /// start the command beside it (`JobsServeClient.find`), and runs the command in the time left
    /// only when serve will not answer and at least `findCommandReserve` is left; otherwise it fails
    /// as the command's own timeout does. The command is never given serve's `--fresh`: it reads the
    /// ledger every time.
    public func find(url: String) throws -> JobMatch {
        let args = ["jobs", "find", "--json", "--url", url]
        guard let serve else { return try call(args) }
        let name = "vani jobs find"
        let deadline = Date().addingTimeInterval(timeout)
        if let answer = try serve.find(args: ["--url", url], timeout: timeout) {
            return try Self.decode(answer, name: name, maxOutputBytes: Self.maxOutputBytes)
        }
        let left = deadline.timeIntervalSinceNow
        guard left >= Self.findCommandReserve else { throw BankError("\(name) did not finish within \(Int(timeout)) s") }
        return try command(args, timeout: left)
    }

    public func markApplied(key: String) throws {
        let job = try mark(key, .applied)
        guard job.mark == .applied else { throw BankError("vani did not record the mark") }
    }
}

/// What the agent does for the two Jobs calls over XPC: the same checks as
/// NativeProtocol (the agent trusts no caller's input), then `vani jobs`. Safari's
/// sandboxed extension cannot start `vani`, so it reaches the Jobs tab's marks this way.
public struct AgentJobsOps: Sendable {
    let jobs: JobsBackend

    public init(jobs: JobsBackend) { self.jobs = jobs }

    public func find(url: String) -> (match: Data?, error: String?) {
        guard let checked = JobLinks.checkedURL(url) else { return (nil, "not an http(s) page URL") }
        do { return (try JSONEncoder().encode(try jobs.find(url: checked)), nil) } catch { return (nil, String(describing: error)) }
    }

    public func markApplied(key: String) -> String? {
        guard let checked = JobLinks.checkedKey(key) else { return "not a posting key" }
        do { try jobs.markApplied(key: checked); return nil } catch { return String(describing: error) }
    }

    /// Re-checks the request, since the agent trusts no caller, and hands vani the rebuilt one.
    public func ingest(payload: Data) -> (reply: Data?, error: String?) {
        do {
            guard payload.count <= JobIngest.maxPayloadBytes, let req = try JSONSerialization.jsonObject(with: payload) as? [String: Any] else {
                return (nil, "not a jobsIngest request")
            }
            return (try jobs.ingest(payload: try JobIngest.payload(from: req)), nil)
        } catch { return (nil, String(describing: error)) }
    }
}

/// The vani agent's Jobs backends, built per call from the settings saved in `storeDir` (a change in
/// the app applies to the next call). `find` goes to the agent's resident `vani jobs serve` for those
/// settings (`JobsClient.find`): it answers in well under a second where the command takes 2-3 s and
/// over a gigabyte per page. A settings change that names another config or state folder stops the
/// old serve (`JobsServeClient.shared`). `markApplied` and `ingest` run the command; an ingest's
/// client carries the serve only so that it can tell serve the ledger was written. The serve is
/// `findOnly`: one from a vani without find is stopped at its hello and not started again.
public struct AgentJobsBackends: Sendable {
    public let storeDir: URL
    public let vaniBinary: URL
    private let warmed = WarmOnce()
    /// A find's whole budget, serve's start included; under the client's XPC call timeout so a hung
    /// vani is an error, not silence.
    public let findTimeout: TimeInterval

    public init(storeDir: URL, vaniBinary: URL, findTimeout: TimeInterval = XPCAgentClient.callTimeout - 1) {
        self.storeDir = storeDir
        self.vaniBinary = vaniBinary
        self.findTimeout = findTimeout
    }

    public var find: AgentJobsOps {
        AgentJobsOps(jobs: DraftSettings.jobsBackend(loadingFrom: storeDir, vaniBinary: vaniBinary, timeout: findTimeout,
                                                     resident: true, findOnly: true))
    }

    public var markApplied: AgentJobsOps {
        AgentJobsOps(jobs: DraftSettings.jobsBackend(loadingFrom: storeDir, vaniBinary: vaniBinary, timeout: findTimeout))
    }

    /// Queueing scraped jobs may drain the inbox into the ledger, so it gets its own ceiling
    /// (`JobsClient.ingestTimeout`).
    public var ingest: AgentJobsOps {
        AgentJobsOps(jobs: DraftSettings.jobsBackend(loadingFrom: storeDir, vaniBinary: vaniBinary,
                                                     timeout: JobsClient.ingestTimeout, resident: true, findOnly: true))
    }

    /// Begins starting serve for the saved settings on a thread of its own, so a find meets a serve
    /// that is already loading; returns at once. Only the first call of this value starts anything
    /// (later ones return): the agent calls it on every browser request, and a serve that died is
    /// started again only by a find, within its starts. Unreadable settings start nothing, and neither
    /// does a warm-up whose settings a change has overtaken: it never replaces the serve a request
    /// started for newer settings (`JobsServeClient.warmShared`).
    public func warm() {
        guard warmed.claim() else { return }
        let storeDir = storeDir, vaniBinary = vaniBinary
        Thread.detachNewThread {
            guard let settings = try? DraftSettings.load(from: storeDir) else { return }
            let paths = settings.jobsPaths
            JobsServeClient.warmShared(binary: vaniBinary, configPath: paths.config, stateDir: paths.state, findOnly: true)
        }
    }

    /// Stops the agent's serve and waits for it to exit (`JobsServeClient.stopShared`, exiting): the
    /// agent calls it before it exits, so no serve outlives it, and none starts after it.
    @discardableResult
    public static func stopServe(grace: TimeInterval = VaniProcess.terminationGrace) -> Bool {
        JobsServeClient.stopShared(grace: grace, exiting: true)
    }
}

/// True for the first `claim` only.
private final class WarmOnce: @unchecked Sendable {
    private let lock = NSLock()
    private var done = false
    func claim() -> Bool {
        lock.lock()
        defer { lock.unlock() }
        if done { return false }
        done = true
        return true
    }
}

/// Safari's route: the Jobs ops go to the agent, which runs `vani jobs`. Unlike drafts and
/// suggestions these are not jobs: they answer in one call and are never queued behind one.
extension XPCAgentClient: JobsBackend {
    public func find(url: String) throws -> JobMatch {
        let r = call { agent, done, box in
            agent.find(url: url) { data, error in
                if let data { box.set(["match": data]) } else { box.set(["error": error ?? "the agent sent no result"]) }
                done.signal()
            }
        }
        guard let data = r["match"] as? Data else { throw BankError(r["error"] as? String ?? "the agent sent no result") }
        do { return try JSONDecoder().decode(JobMatch.self, from: data) } catch { throw BankError("the agent's reply was not understood") }
    }

    public func markApplied(key: String) throws {
        let r = call { agent, done, box in
            agent.markApplied(key: key) { error in
                box.set(error.map { ["error": $0] } ?? ["ok": true])
                done.signal()
            }
        }
        guard r["ok"] as? Bool == true else { throw BankError(r["error"] as? String ?? "the agent did not confirm the mark") }
    }

    public func ingest(payload: Data) throws -> Data {
        // vani may drain the inbox into the ledger, so this waits longer than the other calls.
        let r = call(timeout: Self.ingestCallTimeout) { agent, done, box in
            agent.ingest(payload: payload) { data, error in
                if let data { box.set(["reply": data]) } else { box.set(["error": error ?? "the agent sent no result"]) }
                done.signal()
            }
        }
        guard let data = r["reply"] as? Data else { throw BankError(r["error"] as? String ?? "the agent sent no result") }
        return data
    }
}

public enum JobLinks {
    /// vani refuses a longer URL; so does the extension, so a page URL never gets this far.
    public static let maxURLBytes = 2048
    /// marks.MaxKeyBytes.
    public static let maxKeyBytes = 512

    /// An http(s) URL with a host and no whitespace, control or markup
    /// characters, or nil. A page URL that fails is refused before `vani` starts,
    /// which also keeps vani's exit 2 (a usage error) from reading as "this vani is old".
    public static func checkedURL(_ raw: Any?) -> String? {
        guard let s = raw as? String, !s.isEmpty, s.utf8.count <= maxURLBytes,
              let u = Job.httpURL(s), u.host?.isEmpty == false,
              s.unicodeScalars.allSatisfy({ !CharacterSet.whitespacesAndNewlines.contains($0) && !CharacterSet.controlCharacters.contains($0)
                  && $0 != "<" && $0 != ">" && $0 != "\\" }) else { return nil }
        return s
    }

    /// A posting key as vani writes them (`ats:board:id`): bounded, printable,
    /// with an ats prefix, and never starting with "-" so it cannot read as a flag.
    public static func checkedKey(_ raw: Any?) -> String? {
        guard let s = raw as? String, !s.isEmpty, s.utf8.count <= maxKeyBytes, !s.hasPrefix("-"), s.contains(":"),
              s.unicodeScalars.allSatisfy({ !CharacterSet.whitespacesAndNewlines.contains($0) && !CharacterSet.controlCharacters.contains($0) })
        else { return nil }
        return s
    }
}
