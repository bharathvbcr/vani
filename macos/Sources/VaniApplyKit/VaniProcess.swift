import Foundation

/// Runs Vani's Go CLI as a child process: a minimal environment (never this
/// process's), optional stdin, a ceiling on time and on bytes kept from stdout.
/// The one place the app and the Chrome host start `vani`; `vani draft` and
/// `vani jobs` both go through it.
public enum VaniProcess {
    /// The folder holding this process's executable (the app's Contents/Helpers
    /// for the host and the agent), where the bundled `vani` lives. It never
    /// trusts argv[0]: launchd starts an SMAppService agent with argv[0] set to
    /// the plist's relative BundleProgram, which would resolve against "/".
    public static func helpersDirectory(argv0: String = CommandLine.arguments.first ?? "",
                                        executable: URL? = Bundle.main.executableURL) -> URL {
        if let executable, executable.path.hasPrefix("/") {
            return executable.resolvingSymlinksInPath().deletingLastPathComponent()
        }
        return URL(fileURLWithPath: argv0).resolvingSymlinksInPath().deletingLastPathComponent()
    }

    public struct Outcome: Sendable {
        /// The exit status, or nil when the process could not start or timed out.
        public var status: Int32?
        public var stdout: Data
        public var timedOut: Bool
        /// Why the process could not start, when it could not.
        public var launchError: String?
        /// stdout reached the byte ceiling, so it may be cut short.
        public var truncated = false
        /// stderr, bounded: all of it up to `stderrHead + stderrTail` bytes, else the first
        /// `stderrHead` bytes, `stderrCutMarker`, and the last `stderrTail` bytes (a crash report
        /// is written last, after any amount of logging). Never put in a reply as is: a caller
        /// picks out only lines it knows carry no secret.
        public var stderr = Data()
        /// The caller's `CancelFlag` was set: the child was stopped (SIGTERM, then SIGKILL) and
        /// reaped. `stdout` is whatever the child wrote before it ended (a vani that handles the
        /// SIGTERM writes its reply on the way out), bounded as always, also when a grandchild still
        /// holds the pipe. It may be cut short (a killed child), so a caller uses it only as a whole
        /// reply. Not a failure of the child.
        public var cancelled = false
    }

    /// Vani's default config file for the given distribution channel:
    /// - `.direct`: `~/Library/Application Support/Vani/config.json` (config.Paths in Go CLI)
    /// - `.macAppStore`: `<App Group container>/vani/config.json` (shared across app and agents)
    public static func defaultConfigPath(for channel: DistributionChannel = .current) -> String {
        if let demo = DemoMode.root { return demo.config.path }
        switch channel {
        case .direct:
            return NSHomeDirectory() + "/Library/Application Support/Vani/config.json"
        case .macAppStore:
            return AppGroup.vaniDirectory().appendingPathComponent("config.json").path
        }
    }

    /// Vani's default state folder for the given distribution channel:
    /// - `.direct`: `~/Library/Application Support/Vani/state` (config.Paths in Go CLI on macOS)
    /// - `.macAppStore`: `<App Group container>/vani/state` (shared across app and agents)
    public static func defaultStateDir(for channel: DistributionChannel = .current) -> String {
        if let demo = DemoMode.root { return demo.state.path }
        switch channel {
        case .direct:
            return NSHomeDirectory() + "/Library/Application Support/Vani/state"
        case .macAppStore:
            return AppGroup.vaniDirectory().appendingPathComponent("state", isDirectory: true).path
        }
    }

    /// Vani's own default config file for the current distribution channel.
    public static var defaultConfigPath: String {
        defaultConfigPath(for: .current)
    }

    /// Vani's own default state folder for the current distribution channel.
    public static var defaultStateDir: String {
        defaultStateDir(for: .current)
    }

    /// The environment every `vani` child gets: a fixed PATH, the user's home,
    /// and Vani's config and state locations when set (empty means Vani's default).
    /// When running inside App Sandbox (or when `channel == .macAppStore`), empty
    /// paths are pinned to the shared App Group container so the embedded `vani`
    /// binary shares config and state with the app and login agents.
    /// The Homebrew prefixes (Apple silicon, then Intel) come after the system
    /// folders, so a tool installed there never shadows a system one.
    /// In a demo the home, config and state are the demo root's whatever the caller asked for.
    public static func environment(configPath: String?, stateDir: String?, channel: DistributionChannel? = nil,
                                   demo: DemoRoot? = DemoMode.root) -> [String: String] {
        var env: [String: String] = [
            "PATH": "/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin:/usr/local/bin",
            "HOME": NSHomeDirectory(),
            "USER": NSUserName(),
            "TMPDIR": NSTemporaryDirectory(),
        ]
        let pinAppGroupDefaults = (channel == .macAppStore) || (channel == nil && DistributionChannel.isSandboxed())
        if let configPath, !configPath.isEmpty {
            env["VANI_CONFIG"] = configPath
        } else if pinAppGroupDefaults {
            env["VANI_CONFIG"] = defaultConfigPath(for: .macAppStore)
        }
        if let stateDir, !stateDir.isEmpty {
            env["VANI_STATE_DIR"] = stateDir
        } else if pinAppGroupDefaults {
            env["VANI_STATE_DIR"] = defaultStateDir(for: .macAppStore)
        }
        if let demo {
            env["HOME"] = demo.home.path
            env["TMPDIR"] = demo.temp.path + "/"
            env["VANI_CONFIG"] = demo.config.path
            env["VANI_STATE_DIR"] = demo.state.path
            env["VANI_NO_KEYCHAIN"] = "1"
        }
        return env
    }

    /// How much of the start and of the end of stderr is kept.
    public static let stderrHead = 32 * 1024
    public static let stderrTail = 32 * 1024
    /// Between the kept ends when the middle of stderr was dropped; its own lines, so line-based
    /// reading never joins a marker to log text.
    public static let stderrCutMarker = Data("\n[... stderr cut ...]\n".utf8)

    /// How long a child gets to act on SIGTERM before SIGKILL, and again to be reaped after it.
    public static let terminationGrace: TimeInterval = 1
    /// How often a reader or writer thread looks at its cancel flag while it waits on a pipe.
    private static let pollMilliseconds: Int32 = 100
    /// How often `run` looks at the caller's `CancelFlag` and its deadline while it waits.
    private static let cancelPollMilliseconds: Int32 = 25
    /// How long a stopped child's pipes get to reach end of file. Only a grandchild holding a pipe
    /// open can make it run out; the readers then take what is already in the pipes and end.
    private static let drainGrace: TimeInterval = 0.2

    /// Runs `binary` and returns when it has exited and both of its pipes have ended, or at
    /// `timeout` seconds. A child still running then gets SIGTERM, and SIGKILL after
    /// `terminationGrace` if it ignores that, and the call reports `timedOut` however the child
    /// behaved (closed its pipes and sat, ignored TERM, left a grandchild holding the pipes). The
    /// I/O threads always end with the call: they poll their pipes and stop when told to.
    ///
    /// `cancellation` lets another thread end the call early: once it is set the child gets the
    /// same SIGTERM, then SIGKILL, and is reaped before the call returns `cancelled`, with the stdout the
    /// child managed to write (see `Outcome.cancelled`). A flag set
    /// before the call starts nothing. It is looked at every `cancelPollMilliseconds`.
    ///
    /// `onStdout`, when set, is given every chunk of stdout as it is read, on the reader thread and
    /// in order, past `maxOutputBytes` too (that ceiling bounds only what `Outcome.stdout` keeps), so
    /// a caller can follow a long command's progress; it must return quickly.
    public static func run(_ binary: URL, arguments: [String], environment: [String: String],
                           input: Data? = nil, timeout: TimeInterval, maxOutputBytes: Int,
                           cancellation: CancelFlag? = nil, onStdout: (@Sendable (Data) -> Void)? = nil) -> Outcome {
        guard FileManager.default.isExecutableFile(atPath: binary.path) else {
            return Outcome(status: nil, stdout: Data(), timedOut: false, launchError: "the vani binary is missing at \(binary.path)")
        }
        if cancellation?.isSet == true { return Outcome(status: nil, stdout: Data(), timedOut: false, launchError: nil, cancelled: true) }
        let p = Process()
        p.executableURL = binary
        p.arguments = arguments
        p.environment = environment
        let outPipe = Pipe(), errPipe = Pipe()
        let inPipe = input.map { _ in Pipe() }
        p.standardInput = inPipe ?? FileHandle.nullDevice
        p.standardOutput = outPipe
        p.standardError = errPipe
        let exited = DispatchSemaphore(value: 0)
        p.terminationHandler = { _ in exited.signal() }
        let deadline = DispatchTime.now() + timeout
        do { try p.run() } catch {
            return Outcome(status: nil, stdout: Data(), timedOut: false, launchError: "could not start vani: \(error.localizedDescription)")
        }
        // stdin, stdout and stderr each move on their own thread: any one of
        // them done in sequence before another lets a child that fills one pipe
        // while the parent waits on a different one stall until the timeout.
        let done = DispatchGroup()
        let box = OutputBox()
        let cancel = CancelFlag()
        // The child is gone: what it wrote is already in the pipes, so the readers stop at the first
        // empty read instead of waiting for an end of file a grandchild can hold back.
        let childGone = CancelFlag()
        if let inPipe, let input {
            let writer = inPipe.fileHandleForWriting
            let fd = writer.fileDescriptor
            // A child that exits without reading its input must not raise
            // SIGPIPE in this process; the write then fails with EPIPE instead.
            _ = fcntl(fd, F_SETNOSIGPIPE, 1)
            _ = fcntl(fd, F_SETFL, fcntl(fd, F_GETFL) | O_NONBLOCK)
            spawn(done) {
                feed(input, to: fd, cancel: cancel, childGone: childGone)
                try? writer.close()
            }
        }
        let outFd = outPipe.fileHandleForReading.fileDescriptor, errFd = errPipe.fileHandleForReading.fileDescriptor
        // One byte past the ceiling is read, so a reply of exactly the ceiling is told from a longer one.
        spawn(done) { box.out = drain(outFd, limit: maxOutputBytes + 1, cancel: cancel, childGone: childGone, onChunk: onStdout) }
        spawn(done) { box.err = drainEnds(errFd, head: stderrHead, tail: stderrTail, cancel: cancel, childGone: childGone) }
        defer {
            // Whatever happened, no thread is left on these descriptors when they are closed.
            cancel.set()
            _ = done.wait(timeout: .now() + terminationGrace)
            try? outPipe.fileHandleForReading.close()
            try? errPipe.fileHandleForReading.close()
        }
        // Only a caller that passed a flag waits in short slices, so its cancel is noticed promptly;
        // every other caller keeps the single wait on the deadline.
        var pipesEnded = false, childExited = false
        while !(pipesEnded && childExited) {
            if cancellation?.isSet == true {
                stop(p, exited: exited)
                // The readers have been draining all along. The output is read only once both have
                // ended: a reader still going owns its buffer. Only a grandchild that never stops
                // writing can keep one going past the second wait.
                var drained = done.wait(timeout: .now() + drainGrace) == .success
                if !drained {
                    childGone.set()
                    drained = done.wait(timeout: .now() + terminationGrace) == .success
                }
                guard drained else {
                    return Outcome(status: nil, stdout: Data(), timedOut: false, launchError: nil, cancelled: true)
                }
                let truncated = box.out.count > maxOutputBytes
                return Outcome(status: nil, stdout: truncated ? Data(box.out.prefix(maxOutputBytes)) : box.out, timedOut: false,
                               launchError: nil, truncated: truncated, cancelled: true)
            }
            if DispatchTime.now() >= deadline {
                stop(p, exited: exited)
                return Outcome(status: nil, stdout: Data(), timedOut: true, launchError: nil)
            }
            let slice = cancellation == nil ? deadline : min(deadline, DispatchTime.now() + .milliseconds(Int(cancelPollMilliseconds)))
            if !pipesEnded {
                pipesEnded = done.wait(timeout: slice) == .success
            } else {
                childExited = exited.wait(timeout: slice) == .success
            }
        }
        let truncated = box.out.count > maxOutputBytes
        return Outcome(status: p.terminationStatus, stdout: truncated ? Data(box.out.prefix(maxOutputBytes)) : box.out,
                       timedOut: false, launchError: nil, truncated: truncated, stderr: box.err)
    }

    /// SIGTERM, then SIGKILL after the grace period, then a last short wait for the exit to be
    /// reaped. Foundation reaps the child before it reports it no longer running, so a pid is
    /// signalled only while `isRunning` still says this process owns it: a reused pid is never hit.
    private static func stop(_ p: Process, exited: DispatchSemaphore) {
        if p.isRunning { p.terminate() }
        guard exited.wait(timeout: .now() + terminationGrace) == .timedOut else { return }
        if p.isRunning { kill(p.processIdentifier, SIGKILL) }
        _ = exited.wait(timeout: .now() + terminationGrace)
    }

    /// One short-lived thread per pipe. Not the dispatch pool: a call can sit here for as long as
    /// its timeout, and parked pool threads are what starves everything else.
    private static func spawn(_ group: DispatchGroup, _ body: @escaping @Sendable () -> Void) {
        group.enter()
        let thread = Thread {
            body()
            group.leave()
        }
        thread.stackSize = 256 * 1024
        thread.start()
    }

    /// Read `fd` to end of file, keeping at most `limit` bytes (the rest is drained and dropped),
    /// or until `cancel` is set. It waits in poll(2), so it notices `cancel` within `pollMilliseconds`
    /// even when a grandchild keeps the pipe open and silent. `onChunk` sees every chunk read.
    private static func drain(_ fd: Int32, limit: Int, cancel: CancelFlag, childGone: CancelFlag, onChunk: (@Sendable (Data) -> Void)? = nil) -> Data {
        var out = Data()
        pump(fd, cancel: cancel, childGone: childGone) { bytes in
            onChunk?(Data(bytes))
            if out.count < limit { out.append(contentsOf: bytes.prefix(limit - out.count)) }
        }
        return out
    }

    /// Like `drain`, but keeps the first `head` and the last `tail` bytes, with `stderrCutMarker`
    /// between them when anything was dropped. Memory stays under head + 2 * tail + one chunk.
    private static func drainEnds(_ fd: Int32, head: Int, tail: Int, cancel: CancelFlag, childGone: CancelFlag) -> Data {
        var first = Data(), last = Data(), cut = false
        pump(fd, cancel: cancel, childGone: childGone) { bytes in
            var rest = bytes
            if first.count < head {
                let take = min(head - first.count, rest.count)
                first.append(contentsOf: rest.prefix(take))
                rest = rest.dropFirst(take)
            }
            guard !rest.isEmpty else { return }
            last.append(contentsOf: rest)
            if last.count > 2 * tail { last = Data(last.suffix(tail)); cut = true }
        }
        if last.count > tail { last = Data(last.suffix(tail)); cut = true }
        return cut ? first + stderrCutMarker + last : first + last
    }

    /// Reads `fd` chunk by chunk to end of file or until `cancel` is set, giving each chunk to `sink`.
    /// Once `childGone` is set it also ends when the pipe is empty.
    private static func pump(_ fd: Int32, cancel: CancelFlag, childGone: CancelFlag, _ sink: (ArraySlice<UInt8>) -> Void) {
        var chunk = [UInt8](repeating: 0, count: 64 * 1024)
        while !cancel.isSet {
            let last = childGone.isSet // read before the poll, so an empty pipe is judged after the child ended
            var p = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            let ready = poll(&p, 1, last ? 0 : pollMilliseconds)
            if ready < 0 { if errno == EINTR { continue } else { break } }
            if ready == 0 { if last { break } else { continue } }
            let n = read(fd, &chunk, chunk.count)
            if n < 0 { if errno == EINTR || errno == EAGAIN { continue } else { break } }
            if n == 0 { break }
            sink(chunk.prefix(n))
        }
    }

    /// Write all of `data` to the non-blocking `fd`, giving up on any error (EPIPE: the child
    /// is gone) or when `cancel` or `childGone` is set.
    private static func feed(_ data: Data, to fd: Int32, cancel: CancelFlag, childGone: CancelFlag) {
        var offset = 0
        while offset < data.count, !cancel.isSet, !childGone.isSet {
            let n = data.withUnsafeBytes { write(fd, $0.baseAddress! + offset, data.count - offset) }
            if n >= 0 { offset += n; continue }
            if errno == EINTR { continue }
            guard errno == EAGAIN else { return }
            var p = pollfd(fd: fd, events: Int16(POLLOUT), revents: 0)
            _ = poll(&p, 1, pollMilliseconds)
        }
    }
}

/// A reply type that carries the contract version vani wrote it under (PipelineStatus).
protocol VersionedReply {
    static var supportedVersion: Int { get }
}

extension PipelineStatus: VersionedReply {}
extension FailureReport: VersionedReply {}

private struct VersionProbe: Decodable { var version: Int? }

extension VaniProcess {
    private struct Failure: Decodable {
        var error: String
        var code: String?
    }

    /// Runs a `vani` command that writes one JSON reply on stdout: the value on
    /// exit 0, or `{"error": ...}` on failure, which is thrown as is. stderr is
    /// never shown. `tooOld` explains an exit 2 (a usage error: this vani
    /// predates the command). Setting `cancellation` stops the child (SIGTERM, then SIGKILL)
    /// and throws `VaniCallCancelled`.
    static func call<T: Decodable>(_ binary: URL, _ args: [String], configPath: String?, stateDir: String?,
                                   input: Data? = nil, timeout: TimeInterval, maxOutputBytes: Int,
                                   decoder: JSONDecoder = JSONDecoder(), tooOld: String,
                                   cancellation: CancelFlag? = nil) throws -> T {
        let (out, name) = try finished(binary, args, configPath: configPath, stateDir: stateDir, input: input,
                                       timeout: timeout, maxOutputBytes: maxOutputBytes, cancellation: cancellation)
        guard out.status == 0 else { throw failure(out, name: name, decoder: decoder, tooOld: tooOld) }
        return try decodeReply(out.stdout, name: name, decoder: decoder) {
            failure(out, name: name, decoder: decoder, tooOld: tooOld)
        }
    }

    /// A command's reply, read as `call` reads a command's stdout: a reply of another contract
    /// version (VersionedReply) is refused as that, `{"error": ...}` is thrown as is, and a reply
    /// of the wrong shape names where it went wrong. `unreadable` is the error for bytes that are
    /// no reply at all. `JobsServeClient`'s replies are read here too, so a reply means the same
    /// whichever way it came.
    static func decodeReply<T: Decodable>(_ reply: Data, name: String, decoder: JSONDecoder,
                                          unreadable: () -> BankError) throws -> T {
        // A reply of another contract version is named as that before anything else is read from it:
        // its shape is not this app's to judge.
        if let versioned = T.self as? VersionedReply.Type {
            do {
                if let seen = try decoder.decode(VersionProbe.self, from: reply).version, seen != versioned.supportedVersion {
                    throw BankError("\(name) reports reply version \(seen); this app reads version \(versioned.supportedVersion). Rebuild the app.")
                }
            } catch is DecodingError {
                // JSON whose version this app cannot hold (1.5, a string, 10^23) is a version problem,
                // named without the value; only non-JSON is "without a reply".
                if let object = (try? JSONSerialization.jsonObject(with: reply)) as? [String: Any],
                   let raw = object["version"], !(raw is NSNull) {
                    throw BankError("\(name) sent a reply this app cannot read: version is not an integer this app can hold. Rebuild the app.")
                }
            }
        }
        do {
            return try decoder.decode(T.self, from: reply)
        } catch let error as DecodingError {
            if let reported = try? decoder.decode(Failure.self, from: reply) { throw BankError(reported.error, code: reported.code) }
            if let place = describe(error) { throw BankError("\(name) sent a reply this app cannot read: \(place)") }
            throw unreadable()
        } catch {
            throw unreadable()
        }
    }

    /// The error for a reply past `maxOutputBytes`, however it came.
    static func tooLarge(_ maxOutputBytes: Int) -> BankError {
        let cap = maxOutputBytes >= 1 << 20 ? "\(maxOutputBytes >> 20) MB" : "\(maxOutputBytes >> 10) KB"
        return BankError("vani's reply was larger than \(cap)")
    }

    /// Where a reply of the wrong shape went wrong, as a path of keys and positions and the kind
    /// of mismatch, never the value found there (it may be a secret). Nil for text that is not
    /// JSON at all, which has no path to give.
    static func describe(_ error: DecodingError) -> String? {
        let context: DecodingError.Context, what: String
        switch error {
        case let .typeMismatch(_, c): (context, what) = (c, "has the wrong type")
        case let .valueNotFound(_, c): (context, what) = (c, "is missing a value")
        case let .keyNotFound(key, c):
            return "\(path(c.codingPath + [key])) is missing"
        default: return nil
        }
        return "\(path(context.codingPath)) \(what)"
    }

    private static func path(_ keys: [CodingKey]) -> String {
        guard !keys.isEmpty else { return "the reply" }
        return keys.reduce(into: "") { out, key in
            if let index = key.intValue { out += "[\(index)]" } else { out += (out.isEmpty ? "" : ".") + key.stringValue }
        }
    }

    /// Like `call`, but the reply is handed back as the bytes vani wrote, unchanged:
    /// on exit 0 they must be one JSON object. For a caller that relays the reply as is.
    static func callRaw(_ binary: URL, _ args: [String], configPath: String?, stateDir: String?,
                        input: Data? = nil, timeout: TimeInterval, maxOutputBytes: Int, tooOld: String,
                        extraEnvironment: [String: String] = [:]) throws -> Data {
        let (out, name) = try finished(binary, args, configPath: configPath, stateDir: stateDir, input: input,
                                       timeout: timeout, maxOutputBytes: maxOutputBytes,
                                       extraEnvironment: extraEnvironment)
        if out.status == 0, (try? JSONSerialization.jsonObject(with: out.stdout)) is [String: Any] {
            return out.stdout
        }
        throw failure(out, name: name, decoder: JSONDecoder(), tooOld: tooOld)
    }

    /// Runs the command and refuses what no reply can come from: it did not start, was
    /// cancelled, did not finish in time, or wrote more than the ceiling. Also returns the
    /// command's name: its leading words, before any flag.
    private static func finished(_ binary: URL, _ args: [String], configPath: String?, stateDir: String?,
                                 input: Data?, timeout: TimeInterval, maxOutputBytes: Int,
                                 cancellation: CancelFlag? = nil,
                                 extraEnvironment: [String: String] = [:]) throws -> (Outcome, String) {
        var env = environment(configPath: configPath, stateDir: stateDir)
        for (k, v) in extraEnvironment { env[k] = v }
        let out = run(binary, arguments: args, environment: env,
                      input: input, timeout: timeout, maxOutputBytes: maxOutputBytes, cancellation: cancellation)
        let name = "vani \(args.prefix { !$0.hasPrefix("-") }.prefix(2).joined(separator: " "))"
        if let launchError = out.launchError { throw BankError(launchError) }
        if out.cancelled { throw VaniCallCancelled(command: name) }
        if out.timedOut { throw BankError("\(name) did not finish within \(Int(timeout)) s") }
        if out.truncated { throw tooLarge(maxOutputBytes) }
        return (out, name)
    }

    /// vani's `{"error": ...}` as it wrote it, or an account of the missing reply.
    private static func failure(_ out: Outcome, name: String, decoder: JSONDecoder, tooOld: String) -> BankError {
        if let failure = try? decoder.decode(Failure.self, from: out.stdout) {
            return BankError(failure.error, code: failure.code)
        }
        return BankError(VaniExit.noReply(command: name, out: out, what: "without a reply", tooOld: tooOld))
    }
}

/// The one reading of a vani that exited without a reply this app can use. Exit 2 is vani's usage
/// code, and a Go panic that nothing recovers also exits 2, so 2 alone cannot mean "this vani is
/// too old". vani recovers a panic itself and exits `crash` (exitCrash in main.go) with its last
/// stderr line "vani: crashed: <text>"; an older vani lets the panic exit 2 and Go's own report
/// ("panic: ...", "fatal error: ...") is what stderr holds. A coded `{"error","code"}` reply is
/// read before this is reached, so a usage refusal that names its cause (a relative VANI_CONFIG,
/// code relative_path) never gets here.
public enum VaniExit {
    /// exitUsage in main.go.
    public static let usage: Int32 = 2
    /// exitCrash in main.go (sysexits EX_SOFTWARE).
    public static let crash: Int32 = 70

    /// Most of a crash line shown.
    static let maxCrashLine = 200

    public enum Reading: Equatable, Sendable {
        /// vani crashed; the line says how, bounded and without control characters.
        case crashed(line: String)
        /// exit 2 with nothing to say it was anything but a usage error: an older vani.
        case tooOld
        case other
    }

    public static func read(status: Int32?, stderr: Data) -> Reading {
        let text = String(decoding: stderr, as: UTF8.self)
        if status == crash { return .crashed(line: crashLine(text) ?? "no reason given") }
        if status == usage, let line = goPanicLine(text) { return .crashed(line: line) }
        return status == usage ? .tooOld : .other
    }

    /// "<command> exited N <what>", with the reading appended: how vani crashed, or `tooOld` for exit 2.
    static func noReply(command: String, out: VaniProcess.Outcome, what: String, tooOld: String? = nil) -> String {
        switch read(status: out.status, stderr: out.stderr) {
        case let .crashed(line): return "\(command) crashed: \(line)"
        case .tooOld where tooOld != nil: return "\(command) exited \(out.status ?? -1) \(what) (\(tooOld ?? ""))"
        case .tooOld, .other: return "\(command) exited \(out.status ?? -1) \(what)"
        }
    }

    /// The failure code of a crash: the `code` of vani's own `{"error","code":"crash"}` envelope.
    public static let crashCode = "crash"

    /// The failure code for an exit with no reply: `crashCode` for a crash, else "no_reply".
    static func code(_ out: VaniProcess.Outcome) -> String {
        if case .crashed = read(status: out.status, stderr: out.stderr) { return crashCode }
        return "no_reply"
    }

    private static func lines(_ text: String) -> [String] {
        text.split(whereSeparator: \.isNewline).map { $0.trimmingCharacters(in: .whitespaces) }.filter { !$0.isEmpty }
    }

    private static func bounded(_ s: String) -> String {
        let clean = String(String.UnicodeScalarView(s.unicodeScalars.map { $0.properties.generalCategory == .control ? " " : $0 }))
        return clean.count > maxCrashLine ? String(clean.prefix(maxCrashLine)) + "..." : clean
    }

    private static func crashLine(_ text: String) -> String? {
        let prefix = "vani: crashed: "
        if let line = lines(text).last(where: { $0.hasPrefix(prefix) }) { return bounded(String(line.dropFirst(prefix.count))) }
        return lines(text).last.map(bounded)
    }

    /// The Go runtime's report: a line holding "panic: " or "fatal error: " (at its start, or after
    /// text an unterminated write left on the line) followed by the "goroutine N [" stack header the
    /// runtime always prints after it. The marker line nearest before the last header is the report
    /// (a nested panic prints one line per panic). A marker with no header after it is ordinary
    /// text, not a crash. Nil when stderr holds no report.
    private static func goPanicLine(_ text: String) -> String? {
        let all = lines(text)
        guard let header = all.lastIndex(where: isGoroutineHeader) else { return nil }
        for line in all[..<header].reversed() {
            let panic = line.range(of: "panic: "), fatal = line.range(of: "fatal error: ")
            switch (panic, fatal) {
            case let (p?, f?): return bounded(p.lowerBound < f.lowerBound ? String(line[p.upperBound...]) : String(line[f.lowerBound...]))
            case let (p?, nil): return bounded(String(line[p.upperBound...]))
            case let (nil, f?): return bounded(String(line[f.lowerBound...]))
            case (nil, nil): continue
            }
        }
        return nil
    }

    /// "goroutine 12 [running]:" and its variants ("[chan receive, 3 minutes]:").
    private static func isGoroutineHeader(_ line: String) -> Bool {
        guard line.hasPrefix("goroutine ") else { return false }
        let rest = line.dropFirst("goroutine ".count)
        let digits = rest.prefix { $0.isASCII && $0.isNumber }
        return !digits.isEmpty && rest.dropFirst(digits.count).hasPrefix(" [")
    }
}

extension VaniProcess {
    /// Start a long `vani` job with no timeout: stdin is /dev/null, and stdout
    /// and stderr go to `log` (created 0600 and truncated; a symlink is refused),
    /// never to a pipe, so the job runs on and keeps its output if this app
    /// quits. `onExit` gets the exit status when the job ends while this process
    /// still runs.
    public static func launch(_ program: URL, arguments: [String], environment: [String: String], log: URL,
                              append: Bool = false,
                              onExit: @escaping @Sendable (Int32) -> Void) throws -> LaunchedJob {
        guard FileManager.default.isExecutableFile(atPath: program.path) else {
            throw BankError("the vani binary is missing at \(program.path)")
        }
        try FileManager.default.createDirectory(at: log.deletingLastPathComponent(), withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        // `append` keeps what an earlier child wrote (the schedule agent's daemon, relaunched).
        let fd = open(log.path, O_WRONLY | O_CREAT | (append ? O_APPEND : O_TRUNC) | O_NOFOLLOW | O_CLOEXEC, 0o600)
        guard fd >= 0 else { throw BankError("cannot open the run log \(log.path): \(String(cString: strerror(errno)))") }
        let out = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        defer { try? out.close() } // the child has its own copy once it runs
        let p = Process()
        p.executableURL = program
        p.arguments = arguments
        p.environment = environment
        p.standardInput = FileHandle.nullDevice
        p.standardOutput = out
        p.standardError = out
        p.terminationHandler = { onExit($0.terminationStatus) }
        do { try p.run() } catch {
            throw BankError("could not start vani: \(error.localizedDescription)")
        }
        return LaunchedJob(process: p, log: log)
    }

    /// The last line `vani` wrote about itself in a job's log ("vani: …", the
    /// CLI's own error and warning prefix), bounded to one line; nil when the
    /// log is unreadable or has none. Only the log's last 16 KB are read.
    public static func lastVaniLine(inLog log: URL, maxCharacters: Int = 300) -> String? {
        guard let h = try? FileHandle(forReadingFrom: log) else { return nil }
        defer { try? h.close() }
        let size = (try? h.seekToEnd()) ?? 0
        try? h.seek(toOffset: size > 16_384 ? size - 16_384 : 0)
        guard let data = try? h.readToEnd(), let text = String(data: data, encoding: .utf8) else { return nil }
        let line = text.split(whereSeparator: \.isNewline).last { $0.hasPrefix("vani: ") }
        return line.map { PipelineStatus.bounded(String($0.dropFirst("vani: ".count)), max: maxCharacters) }
    }
}

/// A `vani` job started by `VaniProcess.launch`.
public final class LaunchedJob: @unchecked Sendable {
    private let process: Process
    public let log: URL
    public let pid: Int32
    public let startedAt: Date

    init(process: Process, log: URL, startedAt: Date = Date()) {
        self.process = process
        self.log = log
        pid = process.processIdentifier
        self.startedAt = startedAt
    }

    public var isRunning: Bool { process.isRunning }

    /// The exit status once the job has ended; nil while it runs.
    public var exitStatus: Int32? { process.isRunning ? nil : process.terminationStatus }

    /// SIGTERM: vani cancels the run and records it as cancelled.
    public func stop() {
        if process.isRunning { process.terminate() }
    }

    /// SIGKILL, for a job that ignored `stop()`. Foundation reaps the child before it reports
    /// it no longer running, so the pid is signalled only while it is still this process's.
    public func forceStop() {
        if process.isRunning { kill(process.processIdentifier, SIGKILL) }
    }
}

/// Each field is written by one reader thread and read only after the group
/// has finished.
private final class OutputBox: @unchecked Sendable {
    var out = Data()
    var err = Data()
}

/// A `VaniProcess.call` whose `CancelFlag` was set: the child was stopped and reaped, and there
/// is no reply. The caller asked for this, so it is not vani failing; a caller that superseded
/// the call drops it.
public struct VaniCallCancelled: Error, Equatable, CustomStringConvertible {
    public let command: String
    public var description: String { "\(command) was cancelled" }
}

/// Set once to tell a thread to stop: `run`'s own pipe threads, and (passed as `cancellation`)
/// the call itself.
public final class CancelFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var value = false
    public init() {}
    public var isSet: Bool { lock.lock(); defer { lock.unlock() }; return value }
    public func set() { lock.lock(); value = true; lock.unlock() }
}
