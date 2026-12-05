import Foundation

/// `vani answers serve` (cmd/vani/answersserve.go), kept by the vani agent so Safari's meaning checks do not each start
/// vani and load the embedding model: one process per vani binary, config and state folder, asked one `similar` request
/// at a time over NDJSON, whose result is byte for byte the reply `vani answers similar` prints.
///
/// Only the agent keeps one (`DraftSettings.similar(..., resident: true)`). The Chrome host is a process per native
/// message (nativeport.ts sends `similar` with sendNativeMessage), so a process it started would die with it; it stays
/// one-shot. Nothing starts it but a `similar` request: the app's launch-time `identity` call never does.
///
/// Each request has the one-shot's bounds: vani's own deadline (`serve --timeout`, `SimilarOp.vaniSeconds`) and a hard
/// limit (`SimilarOp.processSeconds` from the request's start). A process that has not answered by the hard limit is
/// terminated, waited for and killed, and the next request starts a fresh one. A request that finds another in flight
/// is not queued behind it. Every failure (busy, a start or hello that fails, a hello of another protocol or without
/// `similar`, a broken pipe, a line that is not a response, an error response, no answer by the hard limit) is
/// `.failed`, and the caller runs the one-shot once in what is left of the same budget (`SimilarLabels.similar`), with
/// the timing's via `fallback`.
///
/// The process exits by itself after 120 s with no request (`answersServeIdle`) and when its stdin closes, which
/// happens when this process ends however it ends; the agent also stops it before it exits (`stopShared(exiting:)`).
/// A replaced vani binary (another inode, size or modification time) is never asked: the process from the old file is
/// stopped at the next request or the agent's next idle check (`sweepShared`). Its memory (about 1.1 GB while the
/// model is loaded) comes back only by the process exiting.
public final class SimilarResident: @unchecked Sendable {
    /// The app's defaults domain (App-Info.plist's bundle id), read by the agent, and the key that turns the resident
    /// process off: `defaults write dev.vbcr.vani.apply similarResident -bool false` makes every request one-shot.
    public static let defaultsDomain = "dev.vbcr.vani.apply"
    public static let defaultsKey = "similarResident"
    /// The wire's major version (`answersServeProtocol`).
    public static let protocolVersion = 1
    /// The longest response line read: a reply is at most `SimilarOp.maxOutputBytes`, and its envelope is short.
    static let maxLineBytes = SimilarOp.maxOutputBytes + (64 << 10)

    public enum Outcome {
        /// The process answered: `reply` is the one-shot's reply object, `warm` whether the model was already loaded.
        case answered([String: Any], warm: Bool)
        /// It did not; `reason` says why. The caller falls back to the one-shot.
        case failed(String)
    }

    /// Whether the resident process is on (the default) in `defaults`: only an explicit false turns it off.
    public static func isEnabled(_ defaults: UserDefaults?) -> Bool {
        (defaults?.object(forKey: defaultsKey) as? Bool) ?? true
    }

    let binary: URL
    let environment: [String: String]
    /// How long a stopped process gets to act on a closed stdin, then on SIGTERM, before SIGKILL.
    let grace: TimeInterval

    private let lock = NSLock()
    private var running: Running?
    /// Bumped by `stop` and `stopIfReplaced`: a start that began before a bump ends its process instead of publishing it.
    private var generation = 0
    /// The file the request in progress would start from, set by `ask` under the lock where it reads the generation
    /// (and cleared when it returns), so `stopIfReplaced` can tell a pending start from a replaced binary.
    private var starting: BinaryIdentity?
    private var busy = false
    /// Set when the shared registry drops this resident (`stopShared`, or `shared` for other paths): `ask` then fails
    /// without starting anything, so a caller still holding it cannot bring a process back. A plain `stop` does not
    /// retire: the next request starts a fresh process.
    private var retired = false
    /// Called by `ask` after it has taken the request and before it starts a process. Tests only.
    var beforeStart: (() -> Void)?
    private var nextID = 0
    private var startsCount = 0

    public init(binary: URL, configPath: String?, stateDir: String?, grace: TimeInterval = VaniProcess.terminationGrace) {
        self.binary = binary
        self.environment = VaniProcess.environment(configPath: configPath, stateDir: stateDir)
        self.grace = grace
    }

    deinit {
        if let r = running { Self.end(r, grace: grace, closeFirst: true) }
    }

    /// How many processes this client has started.
    public var starts: Int { lock.lock(); defer { lock.unlock() }; return startsCount }
    /// The running process's pid, for tests.
    var pid: Int32? { lock.lock(); defer { lock.unlock() }; return running?.process.processIdentifier }

    /// Asks the process one request, starting it if none is running (or the one running is from a replaced binary),
    /// and returns by `hardLimit` whatever happens. Blocks; call it off the main thread.
    public func ask(_ request: SimilarOp.Request, vaniSeconds: Int, until hardLimit: DispatchTime) -> Outcome {
        let identity = BinaryIdentity(binary)
        lock.lock()
        if retired {
            lock.unlock()
            return .failed("the resident process was retired (turned off or replaced); this request is one-shot")
        }
        if busy {
            lock.unlock()
            return .failed("the resident process is answering another request")
        }
        busy = true
        var r = running
        // Read with running: a stop() after this point, however soon, is seen by the start below; and a sweep from
        // here on sees this request's file in `starting`, so it can stop a start from a replaced binary.
        let gen = generation
        starting = identity
        let hook = beforeStart
        lock.unlock()
        defer { lock.lock(); busy = false; starting = nil; lock.unlock() }

        guard let identity else {
            stop()
            return .failed("the vani binary could not be read")
        }
        if let have = r, have.identity != identity || !have.alive {
            detachAndEnd(have)
            r = nil
        }
        if r == nil {
            hook?()
            switch start(identity: identity, generation: gen, vaniSeconds: vaniSeconds, until: hardLimit) {
            case .success(let started): r = started
            case .failure(let e): return .failed(e.reason)
            }
        }
        guard let r else { return .failed("the resident process did not start") }
        lock.lock()
        nextID += 1
        let id = "s\(nextID)"
        lock.unlock()
        var line = Data(#"{"id":"\#(id)","op":"similar","params":"#.utf8)
        line.append(SimilarOp.data(request))
        line.append(contentsOf: Array("}\n".utf8))
        guard Self.write(line, to: r, until: hardLimit) else {
            detachAndEnd(r)
            return .failed("the resident process did not take the request (broken pipe or no room by the hard limit)")
        }
        switch r.lines.next(until: hardLimit, id: id) {
        case .line(let data):
            return answer(data, id: id, from: r)
        case .eof:
            detachAndEnd(r)
            return .failed("the resident process ended before it answered")
        case .tooLong:
            detachAndEnd(r)
            return .failed("the resident process sent a line longer than \(Self.maxLineBytes) bytes")
        case .timedOut:
            detachAndEnd(r, closeFirst: false)
            return .failed("the resident process did not answer by the hard limit; it was stopped")
        }
    }

    /// Stops the process, if one runs, and waits for it to exit: stdin closed, then SIGTERM, then SIGKILL, `grace` apart.
    /// A start in progress ends its process instead of publishing it.
    public func stop() {
        lock.lock()
        let r = running
        running = nil
        generation += 1
        lock.unlock()
        if let r { Self.end(r, grace: grace, closeFirst: true) }
    }

    /// Takes this resident out of use for good: `ask` fails from now on and starts nothing. The caller stops it.
    private func retire() {
        lock.lock()
        retired = true
        generation += 1
        lock.unlock()
    }

    /// Stops the process when it was started from a file the binary's path no longer names, and a start in progress
    /// from such a file.
    func stopIfReplaced() {
        let now = BinaryIdentity(binary)
        lock.lock()
        if let s = starting, s != now { generation += 1 }
        let r = running
        guard let r, now != r.identity else {
            lock.unlock()
            return
        }
        running = nil
        generation += 1
        lock.unlock()
        Self.end(r, grace: grace, closeFirst: true)
    }

    // MARK: one resident per binary and paths

    private struct Key: Hashable { let binary: URL, configPath: String?, stateDir: String? }
    private static let sharedLock = NSLock()
    nonisolated(unsafe) private static var current: (Key, SimilarResident)?
    nonisolated(unsafe) private static var exiting = false

    /// The agent's one resident for this binary, config and state folder; asking for another stops the old one (its
    /// model and vector cache are not the ones now asked about). Nil once the process is exiting: the request is then
    /// one-shot, so no resident outlives the agent.
    public static func shared(binary: URL, configPath: String?, stateDir: String?) -> SimilarResident? {
        let key = Key(binary: binary, configPath: configPath, stateDir: stateDir)
        sharedLock.lock()
        defer { sharedLock.unlock() }
        if exiting { return nil }
        if let (have, r) = current, have == key { return r }
        if let old = current?.1 {
            old.retire()
            DispatchQueue.global().async { old.stop() }
        }
        let r = SimilarResident(binary: binary, configPath: configPath, stateDir: stateDir)
        current = (key, r)
        return r
    }

    /// Stops the shared resident. With `wait` (the default) it returns once the process has exited; without, the stop
    /// runs on a thread of its own and the call returns at once (the off switch, on a request's path). With `exiting`
    /// (the agent's call before it exits) none starts again in this process.
    public static func stopShared(exiting: Bool = false, wait: Bool = true) {
        sharedLock.lock()
        if exiting { self.exiting = true }
        let r = current?.1
        current = nil
        // Retired before the registry lets go of it, so no ask() can slip in between. Lock order: sharedLock, then
        // the instance lock; nothing takes sharedLock while it holds an instance lock.
        r?.retire()
        sharedLock.unlock()
        afterUnregister?()
        guard let r else { return }
        if wait {
            r.stop()
        } else {
            Thread.detachNewThread { r.stop() }
        }
    }

    /// The agent's periodic check: stops the shared resident if its binary was replaced.
    public static func sweepShared() {
        sharedLock.lock()
        let r = current?.1
        sharedLock.unlock()
        r?.stopIfReplaced()
    }

    /// Called by `stopShared` once it has let go of the registry lock, before it stops the resident. Tests only.
    nonisolated(unsafe) static var afterUnregister: (() -> Void)?

    /// Undoes `stopShared(exiting: true)`. Tests only.
    static func clearExiting() {
        sharedLock.lock()
        exiting = false
        current = nil
        sharedLock.unlock()
    }

    // MARK: the process

    /// What identifies the file a process was started from.
    struct BinaryIdentity: Equatable {
        let device: Int32, inode: UInt64, size: Int64, mtimeSeconds: Int, mtimeNanoseconds: Int
        init?(_ url: URL) {
            var st = stat()
            guard stat(url.path, &st) == 0 else { return nil }
            device = st.st_dev
            inode = st.st_ino
            size = st.st_size
            mtimeSeconds = st.st_mtimespec.tv_sec
            mtimeNanoseconds = st.st_mtimespec.tv_nsec
        }
    }

    final class Running: @unchecked Sendable {
        let process: Process
        let stdin: FileHandle
        let identity: BinaryIdentity
        let lines = Lines()
        /// Signalled once when the process exits; a waiter that takes it signals it again for the next.
        let exited: DispatchSemaphore
        private let writeLock = NSLock()
        private var closed = false
        init(process: Process, stdin: FileHandle, identity: BinaryIdentity, exited: DispatchSemaphore) {
            self.process = process
            self.stdin = stdin
            self.identity = identity
            self.exited = exited
        }
        var alive: Bool { process.isRunning && !lines.ended }
        /// Writes all of `data` unless stdin was closed; false on a failed write (the process is gone).
        func write(_ data: Data) -> Bool {
            writeLock.lock()
            defer { writeLock.unlock() }
            if closed { return false }
            return JobsServeClient.writeAll(data, to: stdin.fileDescriptor)
        }
        /// Closes stdin once no write is under way within `wait`; false when one held it that long.
        func closeInput(within wait: TimeInterval) -> Bool {
            guard writeLock.lock(before: Date().addingTimeInterval(wait)) else { return false }
            defer { writeLock.unlock() }
            if !closed {
                closed = true
                try? stdin.close()
            }
            return true
        }
    }

    /// The response lines a process wrote, for the one request waiting on them.
    final class Lines: @unchecked Sendable {
        enum Next { case line(Data), eof, tooLong, timedOut }
        private let lock = NSLock()
        private let ready = DispatchSemaphore(value: 0)
        private var queue: [Data] = []
        private var end: Next?
        var ended: Bool { lock.lock(); defer { lock.unlock() }; return end != nil }
        func push(_ line: Data) { lock.lock(); queue.append(line); lock.unlock(); ready.signal() }
        func finish(_ how: Next) { lock.lock(); if end == nil { end = how }; lock.unlock(); ready.signal() }
        /// The next line whose id is `id`, or a line with no id at all (not a response: the caller stops the process), or
        /// why there is none by `deadline`. An earlier request's late line is dropped.
        func next(until deadline: DispatchTime, id: String) -> Next {
            while true {
                lock.lock()
                if !queue.isEmpty {
                    let line = queue.removeFirst()
                    lock.unlock()
                    let lineID = JobsServeClient.lineID(line)
                    if lineID == nil || lineID == id { return .line(line) }
                    continue
                }
                if let end {
                    lock.unlock()
                    return end
                }
                lock.unlock()
                if ready.wait(timeout: deadline) == .timedOut { return .timedOut }
            }
        }
    }

    private struct StartError: Error { let reason: String }

    /// Spawns `vani answers serve --timeout <vaniSeconds>s` and waits for its hello by `hardLimit`. A hello of another
    /// protocol, or one without `similar`, stops it.
    private func start(identity: BinaryIdentity, generation gen: Int, vaniSeconds: Int, until hardLimit: DispatchTime) -> Result<Running, StartError> {
        let p = Process()
        p.executableURL = binary
        p.arguments = ["answers", "serve", "--timeout", "\(vaniSeconds)s"]
        p.environment = environment
        let stdin = Pipe(), stdout = Pipe()
        p.standardInput = stdin
        p.standardOutput = stdout
        p.standardError = FileHandle.nullDevice
        let exited = DispatchSemaphore(value: 0)
        p.terminationHandler = { _ in exited.signal() }
        do { try p.run() } catch {
            return .failure(StartError(reason: "the resident process did not start: \(error.localizedDescription)"))
        }
        lock.lock()
        startsCount += 1
        lock.unlock()
        let r = Running(process: p, stdin: stdin.fileHandleForWriting, identity: identity, exited: exited)
        // A write after the process died must fail with EPIPE, not raise SIGPIPE in the agent.
        _ = fcntl(r.stdin.fileDescriptor, F_SETNOSIGPIPE, 1)
        let output = stdout.fileHandleForReading
        let lines = r.lines
        let reader = Thread {
            Self.read(output.fileDescriptor, into: lines)
            try? output.close()
        }
        reader.stackSize = 256 * 1024
        reader.start()
        guard Self.write(Data(#"{"id":"hello","op":"hello"}"#.utf8) + Data([0x0A]), to: r, until: hardLimit) else {
            detachAndEnd(r, closeFirst: false)
            return .failure(StartError(reason: "the resident process did not take its hello"))
        }
        let reason: String
        switch r.lines.next(until: hardLimit, id: "hello") {
        case .line(let data):
            if let why = Self.helloProblem(data) {
                reason = why
            } else {
                lock.lock()
                let current = generation == gen
                if current { running = r }
                lock.unlock()
                if current { return .success(r) }
                // stop() or stopIfReplaced() ran while it started: it must not outlive them.
                detachAndEnd(r)
                return .failure(StartError(reason: "the resident process was stopped while it started"))
            }
        case .eof: reason = "the resident process ended before its hello"
        case .tooLong: reason = "the resident process's hello was not a line it sends"
        case .timedOut: reason = "the resident process did not say hello by the hard limit"
        }
        // Off this thread, as a request that times out is: a process that ignores SIGTERM would otherwise hold the
        // caller two graces past its hard limit.
        detachAndEnd(r, closeFirst: false)
        return .failure(StartError(reason: reason))
    }

    /// Why a hello line is not one this client speaks with, or nil.
    static func helloProblem(_ line: Data) -> String? {
        guard let o = (try? JSONSerialization.jsonObject(with: line)) as? [String: Any], o["ok"] as? Bool == true,
              let result = o["result"] as? [String: Any] else {
            return "the resident process's hello was not understood"
        }
        guard let proto = result["protocol"] as? Int, proto == protocolVersion else {
            return "the resident process speaks protocol \(String(describing: result["protocol"])); this app speaks \(protocolVersion)"
        }
        guard (result["ops"] as? [String])?.contains("similar") == true else {
            return "the resident process does not offer similar"
        }
        return nil
    }

    /// The outcome of one response line. A line that is not a response stops the process; an error response leaves it
    /// running unless it said it ends (E_RESTART).
    private func answer(_ line: Data, id: String, from r: Running) -> Outcome {
        guard let o = (try? JSONSerialization.jsonObject(with: line)) as? [String: Any], o["id"] as? String == id,
              let ok = o["ok"] as? Bool else {
            detachAndEnd(r)
            return .failed("the resident process sent a line that is not a response")
        }
        if ok {
            guard let result = o["result"] as? [String: Any], let warm = o["warm"] as? Bool else {
                detachAndEnd(r)
                return .failed("the resident process sent a response without a reply")
            }
            return .answered(result, warm: warm)
        }
        let code = (o["error"] as? [String: Any])?["code"] as? String ?? "unknown"
        if code == "E_RESTART" { detachAndEnd(r) }
        return .failed("the resident process refused the request (\(String(code.prefix(32))))")
    }

    /// Takes `r` out of use and ends it on a thread of its own, so the caller's reply is not held back.
    private func detachAndEnd(_ r: Running, closeFirst: Bool = true) {
        lock.lock()
        if running === r { running = nil }
        lock.unlock()
        let grace = grace
        Thread.detachNewThread { Self.end(r, grace: grace, closeFirst: closeFirst) }
    }

    /// Ends `r`: (with `closeFirst`) its stdin closed and `grace` to exit, then SIGTERM and `grace`, then SIGKILL and
    /// `grace` to be reaped. A pid is signalled only while `isRunning` says this child still owns it (Foundation reaps
    /// before it reports the child gone), as `VaniProcess.stop` does.
    static func end(_ r: Running, grace: TimeInterval, closeFirst: Bool) {
        let closed = r.closeInput(within: 0.25)
        if closeFirst, closed, r.exited.wait(timeout: .now() + grace) == .success { r.exited.signal(); return }
        if r.process.isRunning { r.process.terminate() }
        if r.exited.wait(timeout: .now() + grace) == .success { r.exited.signal(); return }
        if r.process.isRunning { kill(r.process.processIdentifier, SIGKILL) }
        if r.exited.wait(timeout: .now() + grace) == .success { r.exited.signal() }
        if !closed { _ = r.closeInput(within: grace) }
    }

    /// Writes `line` on a thread of its own and waits for it by `deadline`: a process that stops reading cannot hold
    /// the caller past its hard limit (it is ended, which fails the write).
    private static func write(_ line: Data, to r: Running, until deadline: DispatchTime) -> Bool {
        let done = DispatchSemaphore(value: 0)
        let result = WriteResult()
        Thread.detachNewThread {
            result.set(r.write(line))
            done.signal()
        }
        guard done.wait(timeout: deadline) == .success else { return false }
        return result.value
    }

    private final class WriteResult: @unchecked Sendable {
        private let lock = NSLock()
        private var ok = false
        func set(_ v: Bool) { lock.lock(); ok = v; lock.unlock() }
        var value: Bool { lock.lock(); defer { lock.unlock() }; return ok }
    }

    /// Reads lines until the process's stdout ends or sends a line longer than `maxLineBytes`: a complete line is
    /// measured before it is handed on, and so is the unfinished one left in the buffer.
    static func read(_ fd: Int32, into lines: Lines) {
        var buffer = Data()
        var chunk = [UInt8](repeating: 0, count: 64 * 1024)
        while true {
            let n = Foundation.read(fd, &chunk, chunk.count)
            if n < 0, errno == EINTR { continue }
            if n <= 0 { break }
            buffer.append(contentsOf: chunk.prefix(n))
            while let nl = buffer.firstIndex(of: UInt8(ascii: "\n")) {
                guard nl - buffer.startIndex <= maxLineBytes else {
                    lines.finish(.tooLong)
                    return
                }
                lines.push(buffer.subdata(in: buffer.startIndex..<nl))
                buffer.removeSubrange(buffer.startIndex...nl)
            }
            if buffer.count > maxLineBytes {
                lines.finish(.tooLong)
                return
            }
        }
        lines.finish(.eof)
    }
}
