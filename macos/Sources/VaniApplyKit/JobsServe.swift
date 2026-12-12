import Foundation

/// `vani jobs serve`, kept running for the Jobs tab and, in the vani agent, for the browser's page
/// lookups: one process per vani binary, config and state folder, answering
/// `jobs list|stats|gaps|show|export|find|mark|note` over NDJSON on its stdin and stdout
/// (`cmd/vani/jobsserve.go`). Its result for a request is byte for byte the reply
/// `vani jobs <op> --json` prints, so a reply decodes exactly as the command's does.
///
/// It only ever makes the tab faster. It starts in the background on the first request, which,
/// like every request until serve has said hello, runs the command as before. Whenever serve
/// cannot answer a request (it is starting, it died, it speaks another protocol, it was busy, or
/// it refused the request as malformed), `ask` returns nil and the caller runs the command itself.
/// A request the command itself failed is thrown as the command's own error, one serve replaced
/// with a newer request as `VaniCallCancelled`, and one serve gave up on at its deadline as the
/// command's timeout, so falling back never doubles a slow wait.
///
/// `export`, `mark` and `note` write. A write is asked of serve only when serve's hello offers it,
/// and once it has been sent it never falls back to the command: a serve that dies with it open, or
/// fails inside, may have committed the write, so `ask` throws instead of letting the command run it
/// again.
///
/// `find` (the browser's "is this page a posting Vani tracks?") is the vani agent's, and goes
/// through `find(args:timeout:)`, not `ask`: a find that arrives while serve is starting waits for
/// its hello instead of starting a second vani beside it (each holds a gigabyte or more), and runs
/// the command only when serve will not answer it. A find serve refuses (E_BAD_REQUEST) is answered
/// as that failure: the command would refuse the same arguments. After the ledger was written outside serve
/// (`ledgerWritten`), the next find serve answers is asked with `--fresh`, so serve reads the
/// ledger before matching instead of answering from the view it keeps.
public final class JobsServeClient: @unchecked Sendable {
    /// The ops a serve must offer to be asked anything.
    static let requiredOps: Set<String> = ["list", "stats", "gaps", "show"]
    /// The ops serve may answer; anything else always runs the command. One past `requiredOps`
    /// is asked only of a serve whose hello offers it, so an older vani still answers the rest.
    public static let ops: Set<String> = requiredOps.union(["export", "find", "mark", "note"])
    /// The find flag that has serve read the ledger before it matches. Hello names ops but no flags;
    /// the flag ships in the same vani as serve's find op, so a serve that offers find knows it. A
    /// serve that refused it would answer E_BAD_REQUEST, which is that find's answer (an error).
    /// The command is never given it: it reads the ledger every time.
    static let freshFlag = "--fresh"
    /// How long a find waits before asking a busy serve once more; a second E_BUSY runs the command.
    static let busyRetryDelay: TimeInterval = 0.25
    /// How often a find waiting for serve's hello looks again.
    static let helloPoll: TimeInterval = 0.025
    /// The longest request line sent (`serveMaxLine` in jobsserve.go); a longer request runs the
    /// command, so serve never refuses a line it cannot route back.
    static let maxRequestBytes = 4 << 20
    /// The wire's major version (`jobsServeProtocol`).
    public static let protocolVersion = 1
    /// How long serve may take to say hello (it opens the ledger checkpoint and the facts store
    /// first) before this start is given up.
    static let helloTimeout: TimeInterval = 60
    /// How long after serve died a request waits before starting it again.
    static let restartBackoff: TimeInterval = 2
    /// Starts allowed per client: the first and one restart. Past them every request runs the
    /// command, and `unavailable` says why.
    static let maxStarts = 2
    /// How long a stop waits for a request line being written before it stops waiting on the writer:
    /// a write to a serve that reads lasts far less; one that lasts this long is blocked on a serve
    /// that has stopped reading.
    static let closeWait: TimeInterval = 0.25
    /// The longest response line read (a 5,000-job list is about 5 MB; JobsClient caps replies at 16 MB).
    static let maxLineBytes = 32 << 20

    /// What serve answered for a request: the command's reply bytes, or the command's failure.
    public enum Answer: Equatable {
        case reply(Data)
        case failed(message: String)
    }

    let binary: URL
    let environment: [String: String]

    private let lock = NSLock()
    /// The process, from its spawn until it dies or is stopped.
    private var running: Running?
    /// Whether `running` has said hello; requests go to it only then.
    private var ready = false
    /// The ops `running`'s hello offered.
    private var served: Set<String> = []
    private var pending: [String: Waiter] = [:]
    private var nextID = 0
    private var starts = 0
    private var diedAt: Date?
    private var disabled: String?
    private var answeredCount = 0
    /// Ledger writes made outside serve (`ledgerWritten`), and how many of them a find serve answered
    /// with `--fresh` has covered; while the first is ahead, finds are asked fresh.
    private var ledgerWrites = 0
    private var freshThrough = 0

    /// One running `vani jobs serve`.
    private final class Running: @unchecked Sendable {
        let process: Process
        /// The write end of serve's stdin; closing it is how serve is asked to exit.
        let stdin: FileHandle
        let generation: Int
        /// Keeps each request line whole on serve's stdin, and keeps the close from landing in the
        /// middle of a write: after the close the descriptor's number may belong to another file.
        /// Never taken while the client's `lock` is held.
        private let writeLock = NSLock()
        private var closed = false
        var input: Int32 { stdin.fileDescriptor }
        init(process: Process, stdin: FileHandle, generation: Int) {
            self.process = process
            self.stdin = stdin
            self.generation = generation
        }
        /// Writes one whole line by `deadline`: `.failed` when stdin is closed or the write failed
        /// (serve is gone), `.timedOut` when another write held stdin until `deadline` or this one was
        /// still under way then. A write lasts that long only while serve does not read its stdin, so
        /// at `deadline` a write still under way calls `stalled`, which ends serve and so fails the write.
        func write(_ line: Data, until deadline: Date, stalled: @escaping @Sendable () -> Void) -> WriteOutcome {
            guard writeLock.lock(before: deadline) else { return .timedOut }
            defer { writeLock.unlock() }
            if closed { return .failed }
            let watch = WriteWatch()
            DispatchQueue.global().asyncAfter(deadline: .now() + max(0, deadline.timeIntervalSinceNow)) {
                if watch.expire() { stalled() }
            }
            let ok = JobsServeClient.writeAll(line, to: input)
            let expired = !watch.finish()
            if ok { return .written }
            return expired ? .timedOut : .failed
        }
        /// Closes stdin once a write under way has ended. A write blocks only while serve does not
        /// read, so a caller holding the client's `lock` (which serve's reader needs) closes on
        /// another thread (`closeInputLater`).
        func closeInput() {
            writeLock.lock()
            defer { writeLock.unlock() }
            closeLocked()
        }
        /// Closes stdin when no write is under way within `wait`; true once it is closed. False when a
        /// write held it that long: serve is not reading, so it would not see the close either, and
        /// the caller signals serve instead (its end fails that write) and closes later.
        func closeInput(within wait: TimeInterval) -> Bool {
            guard writeLock.lock(before: Date().addingTimeInterval(wait)) else { return false }
            defer { writeLock.unlock() }
            closeLocked()
            return true
        }
        private func closeLocked() {
            guard !closed else { return }
            closed = true
            try? stdin.close()
        }
        func closeInputLater() {
            DispatchQueue.global().async { self.closeInput() }
        }
    }

    enum WriteOutcome { case written, failed, timedOut }

    /// Which of a write's end and its deadline came first.
    private final class WriteWatch: @unchecked Sendable {
        private let lock = NSLock()
        private var settled = false
        /// True when the deadline came first (the write is still under way).
        func expire() -> Bool { lock.lock(); defer { lock.unlock() }; if settled { return false }; settled = true; return true }
        /// True when the write ended first.
        func finish() -> Bool { lock.lock(); defer { lock.unlock() }; if settled { return false }; settled = true; return true }
    }

    /// One request waiting for its line.
    private final class Waiter: @unchecked Sendable {
        let done = DispatchSemaphore(value: 0)
        var line: Data? // nil with done signalled: serve died or was stopped
    }

    /// Whether this client is only ever asked `find` (the vani agent's): a serve whose hello does
    /// not offer find is then of no use, and is stopped at its hello and not started again.
    let findOnly: Bool

    public init(binary: URL, configPath: String?, stateDir: String?, findOnly: Bool = false) {
        self.binary = binary
        self.environment = VaniProcess.environment(configPath: configPath, stateDir: stateDir)
        self.findOnly = findOnly
    }

    /// A client that never starts serve: every request runs the command, and `unavailable` says why.
    convenience init(binary: URL, configPath: String?, stateDir: String?, findOnly: Bool, disabled: String) {
        self.init(binary: binary, configPath: configPath, stateDir: stateDir, findOnly: findOnly)
        self.disabled = disabled
    }

    deinit { stop() }

    // MARK: one client per binary and paths

    private struct Identity: Hashable { let binary: URL, configPath: String?, stateDir: String?, findOnly: Bool }
    private static let sharedLock = NSLock()
    nonisolated(unsafe) private static var current: (Identity, JobsServeClient)?
    /// Set when the process has stopped its serve to exit (`stopShared(exiting: true)`): from then on
    /// `shared` hands out clients that never start serve, so none outlives the process.
    nonisolated(unsafe) private static var exiting = false

    /// The process's one serve for this binary, config and state folder. Asking for another set stops
    /// the old one: its marks and state are not the ones now asked about. `findOnly` as for `init`.
    public static func shared(binary: URL, configPath: String?, stateDir: String?, findOnly: Bool = false) -> JobsServeClient {
        let id = Identity(binary: binary, configPath: configPath, stateDir: stateDir, findOnly: findOnly)
        sharedLock.lock()
        defer { sharedLock.unlock() }
        if exiting {
            return JobsServeClient(binary: binary, configPath: configPath, stateDir: stateDir, findOnly: findOnly,
                                   disabled: "this process is exiting; each Jobs request runs its command")
        }
        if let (have, client) = current, have == id { return client }
        // A caller (or a warm-up) may still hold the replaced client: it must not start a serve that
        // nothing would track or stop. Its requests run the command from now on.
        current?.1.retire("replaced by a serve for other settings; each Jobs request runs its command")
        current?.1.stop()
        let client = JobsServeClient(binary: binary, configPath: configPath, stateDir: stateDir, findOnly: findOnly)
        current = (id, client)
        return client
    }

    /// Why serve is no longer asked (it stopped twice, or speaks another protocol); nil while it is.
    public var unavailable: String? { lock.lock(); defer { lock.unlock() }; return disabled }
    /// Whether a request now goes to serve.
    public var isReady: Bool { lock.lock(); defer { lock.unlock() }; return ready }
    /// How many requests serve has answered (with a reply or the command's failure).
    public var answered: Int { lock.lock(); defer { lock.unlock() }; return answeredCount }
    /// The running serve's pid, for tests that end it.
    var pid: Int32? { lock.lock(); defer { lock.unlock() }; return running?.process.processIdentifier }

    /// Stops serve: its stdin is closed, so it exits once it has answered what it holds, and is
    /// terminated if it has not after the grace period. Waiting requests run the command.
    public func stop() {
        guard let (p, asked) = detach() else { return }
        guard asked else { return } // already terminated
        DispatchQueue.global().asyncAfter(deadline: .now() + VaniProcess.terminationGrace) {
            if p.isRunning { p.terminate() }
        }
    }

    /// Stops serve as `stop` does and waits for it to exit: `grace` to act on its closed stdin, then
    /// SIGTERM and `grace` again, so at most `closeWait` and twice `grace`. For a process about to exit, which must not
    /// leave a serve holding its memory with no one to ask it anything. True when no serve of this
    /// client is left running; false when one outlived both, which is reported, not killed.
    ///
    /// There is no SIGKILL step. `vani jobs serve` exits on a closed stdin and does not catch SIGTERM
    /// (only commands that call signalContext do, and serve does not), so TERM ends it. And a KILL by
    /// pid is safe only while the pid is still this child's: Foundation does not say whether
    /// `isRunning` turns false before or after it reaps the child, so a pid it has reaped while
    /// `isRunning` still reads true may already name another process.
    @discardableResult
    public func stopAndWait(grace: TimeInterval = VaniProcess.terminationGrace) -> Bool {
        guard let (p, asked) = detach() else { return true }
        if asked {
            if Self.waitExit(p, grace) { return true }
            if p.isRunning { p.terminate() }
        }
        return Self.waitExit(p, grace)
    }

    /// Stops the shared serve, if there is one, and waits for it to exit (`stopAndWait`). With
    /// `exiting`, the vani agent's call before it exits, no serve is started again in this process:
    /// `shared` hands out clients that run the command (a find in that window runs it or fails).
    @discardableResult
    public static func stopShared(grace: TimeInterval = VaniProcess.terminationGrace, exiting: Bool = false) -> Bool {
        sharedLock.lock()
        if exiting { self.exiting = true }
        let client = current?.1
        current = nil
        sharedLock.unlock()
        // A caller may already hold this client: once exiting, it must not start a serve after the
        // one stopped here, which nothing would then stop. Disabled first, so a start either lands
        // before the detach (and is stopped with it) or is refused.
        if exiting { client?.retire("this process is exiting; each Jobs request runs its command") }
        return client?.stopAndWait(grace: grace) ?? true
    }

    /// Begins starting the shared serve for these paths (`start`) when it is the current one or none is,
    /// and does nothing when the current serve is another's: a warm-up holding settings read before a
    /// change must not stop the serve a request has since started for the new ones. Nothing once exiting.
    public static func warmShared(binary: URL, configPath: String?, stateDir: String?, findOnly: Bool = false) {
        let id = Identity(binary: binary, configPath: configPath, stateDir: stateDir, findOnly: findOnly)
        sharedLock.lock()
        if exiting { sharedLock.unlock(); return }
        let client: JobsServeClient
        if let (have, c) = current {
            guard have == id else { sharedLock.unlock(); return }
            client = c
        } else {
            client = JobsServeClient(binary: binary, configPath: configPath, stateDir: stateDir, findOnly: findOnly)
            current = (id, client)
        }
        sharedLock.unlock()
        client.start()
    }

    /// Disables this client for good (`unavailable` says `why`): it starts no serve again.
    private func retire(_ why: String) {
        lock.lock()
        if disabled == nil { disabled = why }
        lock.unlock()
    }

    /// Undoes `stopShared(exiting: true)`. Tests only: an exiting process never asks again.
    static func clearExiting() {
        sharedLock.lock()
        exiting = false
        sharedLock.unlock()
    }

    /// Takes the running serve out of use, closes its stdin and releases every waiting request;
    /// returns its process, still to be waited for, and whether it was asked to exit. When a request
    /// line has been blocked on its stdin for `closeWait` (serve stopped reading), the close would wait
    /// on that write, so serve is terminated instead (`asked` false): its end fails the write, and the
    /// close follows on another thread. A stop is so bounded whatever a writer is doing, and stdin is
    /// still never closed under a write.
    private func detach() -> (process: Process, asked: Bool)? {
        lock.lock()
        let r = running
        running = nil
        ready = false
        let waiting = pending
        pending = [:]
        lock.unlock()
        for w in waiting.values { w.done.signal() }
        guard let r else { return nil }
        if r.closeInput(within: Self.closeWait) { return (r.process, true) }
        if r.process.isRunning { r.process.terminate() }
        r.closeInputLater()
        return (r.process, false)
    }

    /// Whether `p` exits within `seconds`.
    private static func waitExit(_ p: Process, _ seconds: TimeInterval) -> Bool {
        let deadline = Date().addingTimeInterval(seconds)
        while p.isRunning {
            if Date() >= deadline { return false }
            Thread.sleep(forTimeInterval: 0.02)
        }
        return true
    }

    /// Begins starting serve in the background when none is running, so the first request meets a
    /// serve already loading. Never waits for it; does nothing once serve is disabled, while it is
    /// backing off after a death, or once its starts are used up.
    public func start() {
        lock.lock()
        if running == nil, disabled == nil { startLocked() }
        lock.unlock()
    }

    /// The ledger was written outside serve (an ingest ran the command), so the view serve keeps
    /// may predate it: the next find serve answers is asked with `--fresh`.
    public func ledgerWritten() {
        lock.lock()
        ledgerWrites += 1
        lock.unlock()
    }

    // MARK: asking

    /// Asks serve for `vani jobs <op> --json <args>`, with `input` as the command's stdin. Nil means
    /// serve cannot answer now and the caller runs the command. Throws `VaniCallCancelled` when
    /// `cancellation` is set or serve replaced the request with a newer one, and the command's
    /// timeout when serve gave up on it. With `writes`, a request serve took and did not settle
    /// (it died with it open, failed inside, or this wait ran out) throws rather than return nil.
    public func ask(op: String, args: [String], input: String? = nil, writes: Bool = false,
                    timeout: TimeInterval, cancellation: CancelFlag? = nil) throws -> Answer? {
        let name = "vani jobs \(op)"
        // As VaniProcess.run: a call cancelled before it began starts nothing.
        if cancellation?.isSet == true { throw VaniCallCancelled(command: name) }
        var params: [String: Any] = ["args": args]
        if let input { params["input"] = input }
        guard Self.ops.contains(op),
              let (id, line) = try exchange(op: op, params: params, name: name, writes: writes,
                                            deadline: Date().addingTimeInterval(timeout), timeout: timeout,
                                            cancellation: cancellation) else { return nil }
        return try settle(line, id: id, name: name, timeout: timeout, writes: writes)
    }

    /// Asks serve for `vani jobs find --json <args>` within `timeout`, for a caller that must not
    /// start a second vani beside a serve that is still starting (the agent: a find may arrive while
    /// the serve it began at launch loads). Unlike `ask`, it starts serve when none is running and
    /// waits for its hello. Nil means serve will not answer this find and the caller runs the command
    /// in the time left: serve is disabled, backing off after a death, could not start, died or was
    /// stopped before its hello or with the request open, does not offer find, was busy twice, or
    /// refused the request. Throws the command's timeout when the time runs out while serve starts,
    /// computes, or does not read the request (a serve that stopped reading is then ended as hung), `VaniCallCancelled` when `cancellation` is set, and as `ask` for serve's answers.
    public func find(args: [String], timeout: TimeInterval, cancellation: CancelFlag? = nil) throws -> Answer? {
        let name = "vani jobs find"
        let deadline = Date().addingTimeInterval(timeout)
        if cancellation?.isSet == true { throw VaniCallCancelled(command: name) }
        guard try awaitHello(until: deadline, name: name, timeout: timeout, cancellation: cancellation) else { return nil }
        lock.lock()
        let offered = served.contains("find"), writes = ledgerWrites, fresh = ledgerWrites > freshThrough
        lock.unlock()
        guard offered else { return nil }
        let params: [String: Any] = ["args": fresh ? args + [Self.freshFlag] : args]
        func exchangeOnce() throws -> (String, Data)? {
            try exchange(op: "find", params: params, name: name, writes: false, deadline: deadline, timeout: timeout,
                         cancellation: cancellation)
        }
        var exchanged = try exchangeOnce()
        // Busy is serve's four requests running: once more after a pause, never in a loop.
        if let (id, line) = exchanged, Self.isBusy(line, id: id), deadline.timeIntervalSinceNow > Self.busyRetryDelay {
            Thread.sleep(forTimeInterval: Self.busyRetryDelay)
            exchanged = try exchangeOnce()
        }
        guard let (id, line) = exchanged else { return nil }
        let answer = try settle(line, id: id, name: name, timeout: timeout, writes: false, refusalIsAnswer: true)
        if case .reply = answer, fresh {
            // Serve read the ledger and matched: the writes counted when the find was sent are
            // covered. A failed find may have failed before it read anything, so it covers none.
            lock.lock()
            freshThrough = max(freshThrough, writes)
            lock.unlock()
        }
        return answer
    }

    /// Waits until serve has said hello, starting it when none is running. False when serve will not
    /// answer now: disabled, backing off after a death, its start failed, or the serve this call waited
    /// for died, was stopped or gave up before its hello. Throws the command's timeout when `deadline`
    /// passes while serve is still starting.
    private func awaitHello(until deadline: Date, name: String, timeout: TimeInterval, cancellation: CancelFlag?) throws -> Bool {
        lock.lock()
        if running == nil, disabled == nil { startLocked() }
        guard let generation = running?.generation else {
            lock.unlock()
            return false
        }
        lock.unlock()
        while true {
            lock.lock()
            let alive = disabled == nil && running?.generation == generation, isReady = ready
            lock.unlock()
            if !alive { return false }
            if isReady { return true }
            if cancellation?.isSet == true { throw VaniCallCancelled(command: name) }
            if Date() >= deadline { throw BankError("\(name) did not finish within \(Int(timeout)) s") }
            Thread.sleep(forTimeInterval: Self.helloPoll)
        }
    }

    /// Sends a request to a serve that has said hello and waits for its line until `deadline`. Nil
    /// when serve was not asked (see `send`) or, for a read, died with the request open. `timeout` is
    /// the call's own, named in its timeout error.
    private func exchange(op: String, params: [String: Any], name: String, writes: Bool, deadline: Date,
                          timeout: TimeInterval, cancellation: CancelFlag?) throws -> (String, Data)? {
        let id: String, waiter: Waiter
        switch send(op: op, params: params, deadline: deadline) {
        case .notAsked: return nil
        case .timedOut:
            // The line was not written whole (serve was not reading), so serve never ran it.
            throw BankError("\(name) did not finish within \(Int(timeout)) s")
        case let .sent(i, w): (id, waiter) = (i, w)
        }
        while waiter.done.wait(timeout: .now() + .milliseconds(25)) == .timedOut {
            if cancellation?.isSet == true {
                forget(id)
                throw VaniCallCancelled(command: name)
            }
            if Date() >= deadline {
                forget(id)
                if writes { throw Self.unsettled(name, "it did not answer within \(Int(timeout)) s") }
                throw BankError("\(name) did not finish within \(Int(timeout)) s")
            }
        }
        guard let line = waiter.line else { // serve died with the request open
            if writes { throw Self.unsettled(name, "vani jobs serve stopped before it answered") }
            return nil
        }
        return (id, line)
    }

    /// Reads serve's line for request `id` (`answer`) and counts it when serve answered.
    private func settle(_ line: Data, id: String, name: String, timeout: TimeInterval, writes: Bool,
                        refusalIsAnswer: Bool = false) throws -> Answer? {
        let answer = try Self.answer(line, id: id, name: name, timeout: timeout, writes: writes, refusalIsAnswer: refusalIsAnswer)
        if answer != nil {
            lock.lock()
            answeredCount += 1
            lock.unlock()
        }
        return answer
    }

    /// Whether `line` is serve's E_BUSY refusal of request `id`.
    static func isBusy(_ line: Data, id: String) -> Bool {
        guard let r = try? JSONDecoder().decode(ServeResponse.self, from: line) else { return false }
        return r.id == id && !r.ok && r.error?.code == "E_BUSY"
    }

    /// The error for a write serve took and did not settle: it may have committed its change.
    static func unsettled(_ name: String, _ why: String) -> BankError {
        if name == "vani jobs export" {
            return BankError("\(name) did not settle (\(why)). It may have written its file and recorded those roles as exported; check before exporting again.")
        }
        return BankError("\(name) did not settle (\(why)). The change may have been written; reload to check.")
    }

    /// Reads one response line for request `id`. Internal so tests can feed it lines. With `writes`,
    /// only a refusal serve makes before running the command (busy, bad request, too large) is nil;
    /// any other line that is not the command's reply or failure throws `unsettled`.
    ///
    /// With `refusalIsAnswer` (a find), E_BAD_REQUEST is the answer, a failure carrying serve's
    /// message: the command parses the same arguments with the same code and would refuse them too,
    /// seconds and a gigabyte later.
    static func answer(_ line: Data, id: String, name: String, timeout: TimeInterval, writes: Bool = false,
                       refusalIsAnswer: Bool = false) throws -> Answer? {
        if let result = okResult(line, id: id) { return .reply(result) }
        guard let r = try? JSONDecoder().decode(ServeResponse.self, from: line), r.id == id else {
            if writes { throw unsettled(name, "vani jobs serve sent a line this app cannot read") }
            return nil
        }
        if r.ok {
            // Not the layout okResult reads: take the result through a parse. Its bytes may differ
            // from the command's, but its value does not.
            guard let object = (try? JSONSerialization.jsonObject(with: line)) as? [String: Any],
                  let result = object["result"],
                  let data = try? JSONSerialization.data(withJSONObject: result, options: [.fragmentsAllowed]) else {
                if writes { throw unsettled(name, "vani jobs serve sent a reply this app cannot read") }
                return nil
            }
            return .reply(data)
        }
        switch r.error?.code {
        case "E_COMMAND":
            return .failed(message: r.error?.message ?? "\(name) failed")
        case "E_SUPERSEDED":
            throw VaniCallCancelled(command: name)
        case "E_TIMEOUT":
            // Serve's own deadline, which is not this wait's. Serve answers a write timed out only
            // while it has written nothing.
            if writes {
                throw BankError("\(name) did not finish in vani jobs serve (\(r.error?.message ?? "its deadline passed")); nothing was written")
            }
            throw BankError("\(name) did not finish within \(Int(timeout)) s")
        case "E_BAD_REQUEST" where refusalIsAnswer:
            return .failed(message: r.error?.message ?? "\(name): vani jobs serve refused the request")
        case "E_BUSY", "E_BAD_REQUEST", "E_TOO_LARGE":
            return nil // refused before it ran: the command answers instead
        default:
            // Internal, or a code this app does not know: a read runs the command instead; a write
            // may have happened.
            if writes { throw unsettled(name, r.error?.message ?? "vani jobs serve failed") }
            return nil
        }
    }

    /// The result bytes of a success line as serve writes it, `{"id":"<id>","ok":true,"result":<R>}`,
    /// without parsing <R>: a list is megabytes, and the command's own bytes are what is decoded.
    static func okResult(_ line: Data, id: String) -> Data? {
        let head = Data(#"{"id":"\#(id)","ok":true,"result":"#.utf8)
        guard line.count > head.count + 1, line.starts(with: head), line.last == UInt8(ascii: "}") else { return nil }
        return line.subdata(in: (line.startIndex + head.count)..<(line.endIndex - 1))
    }

    /// The id a response line starts with (`{"id":"<id>",`), without parsing the line.
    static func lineID(_ line: Data) -> String? {
        let head = Data(#"{"id":""#.utf8)
        guard line.starts(with: head) else { return nil }
        let rest = line[(line.startIndex + head.count)...]
        guard let end = rest.firstIndex(of: UInt8(ascii: "\"")), end - rest.startIndex <= 32 else { return nil }
        return String(data: line.subdata(in: rest.startIndex..<end), encoding: .utf8)
    }

    static func requestLine(id: String, op: String, params: [String: Any]) -> Data? {
        guard var line = try? JSONSerialization.data(withJSONObject: ["id": id, "op": op, "params": params]) else { return nil }
        line.append(UInt8(ascii: "\n"))
        return line
    }

    struct ServeResponse: Decodable {
        let id: String
        let ok: Bool
        let error: ServeError?
    }

    struct ServeError: Decodable {
        let code: String
        let message: String
    }

    struct HelloResponse: Decodable {
        let id: String
        let ok: Bool
        let result: Hello?
    }

    struct Hello: Decodable {
        let `protocol`: Int
        let ops: [String]
    }

    /// Writes the request to a serve that has said hello and registers its waiter. Nil when
    /// serve is not to be asked now: disabled, backing off after a death, not ready (in which
    /// case a start is begun in the background if none is under way), not offering `op`, or the
    /// request is longer than serve reads.
    private enum Sent { case sent(String, Waiter), notAsked, timedOut }

    private func send(op: String, params: [String: Any], deadline: Date) -> Sent {
        lock.lock()
        guard disabled == nil else { lock.unlock(); return .notAsked }
        guard let r = running else {
            startLocked()
            lock.unlock()
            return .notAsked
        }
        guard ready, served.contains(op), let (id, w, line) = registerLocked(op: op, params: params) else { lock.unlock(); return .notAsked }
        guard line.count <= Self.maxRequestBytes else {
            pending[id] = nil
            lock.unlock()
            return .notAsked
        }
        lock.unlock()
        switch writeRequest(line, id: id, to: r, deadline: deadline) {
        case .written: return .sent(id, w)
        case .failed: return .notAsked
        case .timedOut: return .timedOut
        }
    }

    /// Registers a waiter for a new request and returns its line. Called with `lock` held.
    private func registerLocked(op: String, params: [String: Any]) -> (String, Waiter, Data)? {
        nextID += 1
        let id = String(nextID)
        guard let line = Self.requestLine(id: id, op: op, params: params) else { return nil }
        let w = Waiter()
        pending[id] = w
        return (id, w, line)
    }

    /// Writes a request line to serve, whole, without holding `lock`: serve reads stdin only while
    /// it can write stdout, and stdout is read by a thread that needs `lock`. A failed write means
    /// serve is gone; the request runs the command. A write still under way at `deadline` means serve
    /// has stopped reading: it is taken as hung and ended as a death is (`diedLocked`, so a restart
    /// counts against `maxStarts`), which fails the write. A serve that reads but answers late is not
    /// ended: its write is long done, and the wait for its line runs out as a timeout.
    private func writeRequest(_ line: Data, id: String, to r: Running, deadline: Date) -> WriteOutcome {
        let outcome = r.write(line, until: deadline) { [weak self] in
            guard let self else { return }
            self.lock.lock()
            self.diedLocked(r.generation)
            self.lock.unlock()
        }
        if outcome != .written {
            lock.lock()
            pending[id] = nil
            if outcome == .failed { diedLocked(r.generation) }
            lock.unlock()
        }
        return outcome
    }

    private func forget(_ id: String) {
        lock.lock()
        pending[id] = nil
        lock.unlock()
    }

    // MARK: the process

    /// Spawns serve and asks for its hello on a thread of its own; requests run the command until
    /// it answers. Called with `lock` held and no process running.
    private func startLocked() {
        if let diedAt, Date().timeIntervalSince(diedAt) < Self.restartBackoff { return }
        guard starts < Self.maxStarts else {
            disabled = "vani jobs serve stopped twice; each Jobs request runs its command instead"
            return
        }
        starts += 1
        let p = Process()
        p.executableURL = binary
        p.arguments = ["jobs", "serve"]
        p.environment = environment
        let stdin = Pipe(), stdout = Pipe()
        p.standardInput = stdin
        p.standardOutput = stdout
        p.standardError = FileHandle.nullDevice
        do { try p.run() } catch {
            diedAt = Date()
            return
        }
        // Foundation closes this process's copies of the child's ends (stdin's read end, stdout's
        // write end) once the child runs, so serve sees EOF when stdin is closed here and the
        // reader sees EOF when serve exits. They are not closed here a second time: a descriptor
        // number closed twice may by then belong to someone else.
        let r = Running(process: p, stdin: stdin.fileHandleForWriting, generation: starts)
        // A write after serve died must fail with EPIPE, not raise SIGPIPE in the app.
        _ = fcntl(r.input, F_SETNOSIGPIPE, 1)
        running = r
        ready = false
        let output = stdout.fileHandleForReading
        let reader = Thread { [weak self] in
            self?.read(output.fileDescriptor, generation: r.generation)
            try? output.close()
        }
        reader.stackSize = 256 * 1024
        reader.start()
        guard let (id, w, line) = registerLocked(op: "hello", params: ["protocol": Self.protocolVersion, "host": "VaniApply"]) else {
            diedLocked(r.generation)
            return
        }
        let greeter = Thread { [weak self] in
            guard let self,
                  self.writeRequest(line, id: id, to: r, deadline: Date().addingTimeInterval(Self.helloTimeout)) == .written else { return }
            self.greet(r, id: id, waiter: w)
        }
        greeter.stackSize = 128 * 1024
        greeter.start()
    }

    /// Waits for serve's hello and marks it ready, or stops it: a serve that does not say hello,
    /// or speaks another protocol, is not asked anything.
    private func greet(_ r: Running, id: String, waiter: Waiter) {
        let answered = waiter.done.wait(timeout: .now() + Self.helloTimeout) == .success
        lock.lock()
        defer { lock.unlock() }
        pending[id] = nil
        guard running?.generation == r.generation else { return } // stopped or died meanwhile
        guard answered, let line = waiter.line,
              let hello = try? JSONDecoder().decode(HelloResponse.self, from: line), hello.id == id, hello.ok,
              let result = hello.result else {
            diedLocked(r.generation)
            return
        }
        guard result.protocol == Self.protocolVersion, Self.requiredOps.isSubset(of: Set(result.ops)) else {
            disabled = "vani jobs serve speaks protocol \(result.protocol); this app speaks \(Self.protocolVersion). Rebuild the app."
            diedLocked(r.generation)
            return
        }
        if findOnly, !result.ops.contains("find") {
            disabled = "vani jobs serve does not offer find; each find runs its command. Rebuild the app."
            diedLocked(r.generation)
            return
        }
        served = Set(result.ops)
        ready = true
    }

    /// Reads response lines until serve's stdout ends, handing each to its waiter.
    private func read(_ fd: Int32, generation: Int) {
        var buffer = Data()
        var chunk = [UInt8](repeating: 0, count: 256 * 1024)
        while true {
            let n = Foundation.read(fd, &chunk, chunk.count)
            if n < 0, errno == EINTR { continue }
            if n <= 0 { break }
            buffer.append(contentsOf: chunk.prefix(n))
            while let nl = buffer.firstIndex(of: UInt8(ascii: "\n")) {
                let line = buffer.subdata(in: buffer.startIndex..<nl)
                buffer.removeSubrange(buffer.startIndex...nl)
                deliver(line)
            }
            if buffer.count > Self.maxLineBytes { break } // not a line serve writes: treat it as dead
        }
        lock.lock()
        diedLocked(generation)
        lock.unlock()
    }

    private func deliver(_ line: Data) {
        guard let id = Self.lineID(line) else { return }
        lock.lock()
        let w = pending.removeValue(forKey: id)
        lock.unlock()
        w?.line = line
        w?.done.signal()
    }

    /// Serve `generation` died or was given up: every waiting request runs the command, and a
    /// later one may start serve again after the backoff. Called with `lock` held.
    private func diedLocked(_ generation: Int) {
        guard let r = running, r.generation == generation else { return }
        running = nil
        ready = false
        diedAt = Date()
        let waiting = pending
        pending = [:]
        for w in waiting.values { w.done.signal() }
        r.closeInputLater() // `lock` is held: a write under way may need serve's reader to finish
        if r.process.isRunning { r.process.terminate() }
    }

    /// Writes all of `data` to the blocking `fd`; false on any error (EPIPE: serve is gone).
    static func writeAll(_ data: Data, to fd: Int32) -> Bool {
        var offset = 0
        while offset < data.count {
            let n = data.withUnsafeBytes { write(fd, $0.baseAddress! + offset, data.count - offset) }
            if n > 0 { offset += n; continue }
            if n < 0, errno == EINTR { continue }
            return false
        }
        return true
    }
}
