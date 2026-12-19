import Foundation

/// Where `vani draft` finds Vani's config and state, and which Anthropic
/// account (Console organisation) anthropic-account launches it with. Kept
/// beside the bank in the App Group folder so the app and the Chrome host read
/// the same values. Empty paths mean Vani's own default
/// (~/Library/Application Support/Vani); an empty account lets anthropic-account
/// pick (the first line of ~/.anthropic-accounts).
public struct DraftSettings: Codable, Equatable, Sendable {
    public var vaniConfig: String
    public var vaniStateDir: String
    /// A name from `anthropic-account list`, passed as `--account`. A name, not
    /// a secret; the key and any workspace id stay with anthropic-account.
    public var anthropicAccount: String
    /// Days of age that halve a job's freshness bonus in the Jobs ranking
    /// (`vani jobs --half-life`). nil leaves it to Vani's default (10 days).
    public var jobsHalfLifeDays: Double?
    /// App-scoped security-scoped bookmark for a user-selected `vaniConfig`
    /// path in sandboxed Mac App Store builds. Omitted when empty or direct.
    public var vaniConfigBookmark: Data?
    /// App-scoped security-scoped bookmark for a user-selected `vaniStateDir`
    /// path in sandboxed Mac App Store builds. Omitted when empty or direct.
    public var vaniStateDirBookmark: Data?

    public init(vaniConfig: String = "", vaniStateDir: String = "", anthropicAccount: String = "",
                jobsHalfLifeDays: Double? = nil,
                vaniConfigBookmark: Data? = nil, vaniStateDirBookmark: Data? = nil) {
        self.vaniConfig = vaniConfig
        self.vaniStateDir = vaniStateDir
        self.anthropicAccount = anthropicAccount
        self.jobsHalfLifeDays = jobsHalfLifeDays
        self.vaniConfigBookmark = vaniConfigBookmark
        self.vaniStateDirBookmark = vaniStateDirBookmark
    }

    /// Active security-scoped bookmarks for any custom external paths stored in these settings.
    public var securityScopedBookmarks: [Data] {
        var out: [Data] = []
        if !vaniConfig.isEmpty, let b = vaniConfigBookmark { out.append(b) }
        if !vaniStateDir.isEmpty, let b = vaniStateDirBookmark { out.append(b) }
        return out
    }

    // Every field may be absent, so a file saved before a field existed still
    // loads. A file from before accounts carries "anthropicWorkspace"; it is
    // ignored, because a workspace now belongs to its account's registry line.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        vaniConfig = try c.decodeIfPresent(String.self, forKey: .vaniConfig) ?? ""
        vaniStateDir = try c.decodeIfPresent(String.self, forKey: .vaniStateDir) ?? ""
        anthropicAccount = try c.decodeIfPresent(String.self, forKey: .anthropicAccount) ?? ""
        // A half-life that is not a usable number reads as unset rather than failing the whole file.
        jobsHalfLifeDays = (try? c.decodeIfPresent(Double.self, forKey: .jobsHalfLifeDays)).flatMap { $0 }.flatMap(Self.usableHalfLife)
        vaniConfigBookmark = try? c.decodeIfPresent(Data.self, forKey: .vaniConfigBookmark)
        vaniStateDirBookmark = try? c.decodeIfPresent(Data.self, forKey: .vaniStateDirBookmark)
    }

    /// `days` when `vani jobs --half-life` accepts it (more than 0, at most a year).
    static func usableHalfLife(_ days: Double) -> Double? {
        days.isFinite && days > 0 && days <= JobsClient.maxHalfLifeDays ? days : nil
    }

    static func url(in directory: URL) -> URL { directory.appendingPathComponent(fileName) }

    /// The settings file exists but cannot be used. Reading it as defaults would point vani at the
    /// wrong config and account, so every consumer must refuse or say so, never carry on.
    public struct LoadError: Error, Equatable, CustomStringConvertible, Sendable {
        public static let code = "settings"
        public let reason: String
        public var description: String {
            "Draft settings (\(DraftSettings.fileName)) are unreadable: \(reason). Fix or delete the file, or save the settings again in Vani Apply."
        }
        public var reply: DraftReply { .failure(Self.code, description) }
    }

    static let fileName = "draft-settings.json"
    static let maxFileBytes = 256 * 1024

    /// A missing file is the defaults (nothing was ever saved). A file that is present but cannot
    /// be read or decoded throws `LoadError`. A regular file over `maxFileBytes` is refused before it is read.
    public static func load(from directory: URL) throws -> DraftSettings {
        let file = url(in: directory)
        switch PathProbe.leaf(file) {
        case .absent:
            return DraftSettings()
        case .danglingLink:
            throw LoadError(reason: "cannot be read (a link to a missing file)")
        case .notRegular, .unavailable:
            throw LoadError(reason: "cannot be read")
        case .regular(let bytes) where bytes > Int64(maxFileBytes):
            throw LoadError(reason: "larger than \(maxFileBytes) bytes")
        case .regular:
            break
        }
        let data: Data
        do { data = try Data(contentsOf: file) } catch let e as CocoaError where e.code == .fileReadNoSuchFile && PathProbe.isAbsent(file) {
            // Only a path lstat reports as absent is "never saved"; a dangling symlink is present but unreadable.
            return DraftSettings()
        } catch {
            throw LoadError(reason: "cannot be read (\((error as NSError).domain) \((error as NSError).code))")
        }
        do { return try JSONDecoder().decode(DraftSettings.self, from: data) } catch {
            throw LoadError(reason: "not valid settings JSON")
        }
    }

    /// Paths must be absolute (or empty for the default). The account is
    /// trimmed and must be a name anthropic-account accepts (or empty).
    public func validated() throws -> DraftSettings {
        for (name, p) in [("Vani config", vaniConfig), ("Vani state folder", vaniStateDir)] where !p.isEmpty {
            guard p.hasPrefix("/"), !p.contains("\0"), p.utf8.count <= 1024 else { throw BankError("\(name) must be an absolute path") }
        }
        var out = self
        if let d = jobsHalfLifeDays {
            guard let ok = Self.usableHalfLife(d) else {
                throw BankError("Freshness half-life must be more than 0 and at most \(Int(JobsClient.maxHalfLifeDays)) days")
            }
            out.jobsHalfLifeDays = ok
        }
        if vaniConfig.isEmpty { out.vaniConfigBookmark = nil }
        if vaniStateDir.isEmpty { out.vaniStateDirBookmark = nil }
        out.anthropicAccount = anthropicAccount.trimmingCharacters(in: .whitespacesAndNewlines)
        guard out.anthropicAccount.isEmpty || AnthropicAccount.isValidName(out.anthropicAccount) else {
            throw BankError("Anthropic account must be a name from anthropic-account list (letters, digits, . _ -)")
        }
        return out
    }

    public func save(to directory: URL) throws {
        let checked = try validated()
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        _ = chmod(directory.path, 0o700)
        let enc = JSONEncoder()
        enc.outputFormatting = [.sortedKeys, .withoutEscapingSlashes]
        let data = try enc.encode(checked)
        let target = Self.url(in: directory)
        let tmp = directory.appendingPathComponent(".draft-settings.\(UUID().uuidString).tmp")
        let fd = open(tmp.path, O_WRONLY | O_CREAT | O_TRUNC | O_CLOEXEC, 0o600)
        if fd < 0 {
            throw BankError("cannot write draft settings: \(String(cString: strerror(errno)))")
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
            let errStr = writeErr != 0 ? String(cString: strerror(writeErr)) : "short write"
            throw BankError("cannot write draft settings: \(errStr)")
        }
        if fcntl(fd, F_FULLFSYNC) != 0 && fsync(fd) != 0 {
            let err = errno
            close(fd)
            unlink(tmp.path)
            throw BankError("cannot sync draft settings temp file: \(String(cString: strerror(err)))")
        }
        if close(fd) != 0 {
            let err = errno
            unlink(tmp.path)
            throw BankError("cannot close draft settings temp file: \(String(cString: strerror(err)))")
        }
        if rename(tmp.path, target.path) != 0 {
            let err = errno
            unlink(tmp.path)
            throw BankError("cannot replace draft settings: \(String(cString: strerror(err)))")
        }
        let dirFd = open(directory.path, O_RDONLY | O_CLOEXEC)
        if dirFd >= 0 {
            if fcntl(dirFd, F_FULLFSYNC) != 0 { _ = fsync(dirFd) }
            close(dirFd)
        }
    }

    /// The config and state folder vani is run with (nil: vani's default).
    public var jobsPaths: (config: String?, state: String?) {
        (vaniConfig.isEmpty ? nil : vaniConfig, vaniStateDir.isEmpty ? nil : vaniStateDir)
    }

    /// `vani jobs` with the same config and state folder as drafting, so the app's Jobs
    /// tab, the Chrome host and the agent all read and write one set of marks. It reads no key.
    /// `resident` asks the process's one `vani jobs serve` for these paths (JobsServeClient.shared)
    /// to answer the views and find; only the app and the vani agent set it, so a short-lived
    /// process (the Chrome host) starts no serve. `findOnly` marks the vani agent's serve, which is
    /// only ever asked find (`JobsServeClient.init`).
    /// `exportTimeout` bounds an export (`JobsClient.exportTimeout`, longer than a view's).
    public func jobsClient(vaniBinary: URL, timeout: TimeInterval = JobsClient.timeout,
                           exportTimeout: TimeInterval = JobsClient.exportTimeout, resident: Bool = false,
                           findOnly: Bool = false, jarvis: JarvisLocation.State = .absent) -> JobsClient {
        let (config, state) = jobsPaths
        return JobsClient(vaniBinary: vaniBinary, configPath: config, stateDir: state,
                          halfLifeDays: jobsHalfLifeDays, timeout: timeout, exportTimeout: exportTimeout,
                          serve: resident ? JobsServeClient.shared(binary: vaniBinary, configPath: config, stateDir: state, findOnly: findOnly) : nil,
                          jarvis: jarvis)
    }

    /// A runner for `vaniBinary` with these paths and this account. By default
    /// it launches through the installed anthropic-account when the config names
    /// the anthropic provider. Callers must pass an explicit `jarvis` state so
    /// model-backed launches never silently drop Jarvis PII containment.
    public func runner(vaniBinary: URL,
                       keys: DraftRunner.KeySource = .anthropicAccount(AnthropicAccount.locate()),
                       keychainTimeout: TimeInterval = DraftRunner.keychainTimeout,
                       decisionKey: KeyLookup? = nil,
                       jarvis: JarvisLocation.State) -> DraftRunner {
        DraftRunner(vaniBinary: vaniBinary,
                    configPath: vaniConfig.isEmpty ? nil : vaniConfig,
                    stateDir: vaniStateDir.isEmpty ? nil : vaniStateDir,
                    keys: keys,
                    account: anthropicAccount.isEmpty ? nil : anthropicAccount,
                    keychainTimeout: keychainTimeout,
                    decisionKey: decisionKey,
                    jarvis: jarvis)
    }

    /// The runner for the settings saved in `directory`. When the file is present but unreadable
    /// the runner refuses every launch with code "settings" and the reason.
    public static func runner(loadingFrom directory: URL, vaniBinary: URL,
                              keys: DraftRunner.KeySource = .anthropicAccount(AnthropicAccount.locate())) -> DraftRunner {
        let jarvis = JarvisLocation.load(from: directory)
        do { return try load(from: directory).runner(vaniBinary: vaniBinary, keys: keys, jarvis: jarvis) } catch let e as LoadError {
            return DraftRunner(vaniBinary: vaniBinary, keys: keys, jarvis: jarvis, refusal: e.reply)
        } catch {
            return DraftRunner(vaniBinary: vaniBinary, keys: keys, jarvis: jarvis, refusal: .failure(LoadError.code, String(describing: error)))
        }
    }

    /// The `similar` backend (`vani answers similar`) for the settings saved in `directory`, with the same config and state
    /// folder as drafting, so it embeds with the configured snapshot and shares its vector cache. It reads no key. With an
    /// unreadable file every request is unavailable, with the reason: never the default config.
    ///
    /// `resident` (the vani agent's) asks the agent's shared `vani answers serve` first (SimilarResident.swift) unless
    /// `defaults` (the app's domain) turns it off, in which case a resident already running is stopped on a thread of its
    /// own (its graces would otherwise come out of this request's budget), so its memory comes back now rather than at
    /// its idle exit. The Chrome host passes false: it is a process per message.
    public static func similar(loadingFrom directory: URL, vaniBinary: URL, resident: Bool = false,
                               defaults: UserDefaults? = UserDefaults(suiteName: SimilarResident.defaultsDomain)) -> SimilarBackend {
        do {
            let s = try load(from: directory)
            let config = s.vaniConfig.isEmpty ? nil : s.vaniConfig, state = s.vaniStateDir.isEmpty ? nil : s.vaniStateDir
            var kept: SimilarResident?
            if resident {
                if SimilarResident.isEnabled(defaults) {
                    kept = SimilarResident.shared(binary: vaniBinary, configPath: config, stateDir: state)
                } else {
                    SimilarResident.stopShared(wait: false)
                }
            }
            return SimilarLabels(vaniBinary: vaniBinary, configPath: config, stateDir: state, timeout: SimilarOp.processSeconds,
                                 resident: kept)
        } catch {
            return RefusingSimilarBackend(reason: "the app's settings could not be read: \(String(describing: error))")
        }
    }

    /// The Jobs backend for the settings saved in `directory`; with an unreadable file every call
    /// throws the `LoadError`, so no mark or find runs against the default config and state.
    /// `resident` and `findOnly` as for `jobsClient`.
    public static func jobsBackend(loadingFrom directory: URL, vaniBinary: URL, timeout: TimeInterval = JobsClient.timeout,
                                   resident: Bool = false, findOnly: Bool = false) -> JobsBackend {
        let jarvis = JarvisLocation.load(from: directory)
        do {
            return try load(from: directory).jobsClient(vaniBinary: vaniBinary, timeout: timeout, resident: resident, findOnly: findOnly, jarvis: jarvis)
        } catch {
            return RefusingJobsBackend(error: BankError(String(describing: error)))
        }
    }

    /// The diagnostic bundle backend (`vani support bundle --diagnostic-stdin --json`) for the
    /// settings saved in `directory`. With an unreadable settings file every call refuses rather
    /// than falling back to default config/state.
    public static func diagnosticBundleBackend(loadingFrom directory: URL, vaniBinary: URL,
                                               timeout: TimeInterval = DiagnosticBundleClient.timeout) -> DiagnosticBundleBackend {
        let jarvis = JarvisLocation.load(from: directory)
        do {
            let paths = try load(from: directory).jobsPaths
            return DiagnosticBundleClient(vaniBinary: vaniBinary, configPath: paths.config,
                                          stateDir: paths.state, timeout: timeout, jarvis: jarvis)
        } catch {
            return RefusingDiagnosticBundleBackend(error: BankError(String(describing: error), code: LoadError.code))
        }
    }
}
