import Foundation

/// Where `jarvis serve` lives. The Chrome host reads `jarvis.json` beside the
/// bank. There is no network listener: vani talks to the binary on stdin.
public struct JarvisLocation: Equatable, Sendable {
    public var binary: String
    public var root: String
    public var bank: String

    public static let fileName = "jarvis.json"

    public init(binary: String, root: String, bank: String = "") {
        self.binary = binary
        self.root = root
        self.bank = bank
    }

    /// A missing file is "not configured", which the caller reports as a check
    /// that did not run. A present file that is not a small JSON object is the
    /// same, rather than a path guessed from somewhere else.
    public static func load(from directory: URL) -> JarvisLocation? {
        if let binary = ProcessInfo.processInfo.environment["VANI_JARVIS_BINARY"],
           let root = ProcessInfo.processInfo.environment["VANI_JARVIS_ROOT"],
           let loc = JarvisLocation(binary: binary, root: root, bank: ProcessInfo.processInfo.environment["VANI_JARVIS_BANK"] ?? "").checked {
            return loc
        }
        let file = directory.appendingPathComponent(fileName)
        guard let data = try? Data(contentsOf: file), data.count <= 8192,
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let binary = obj["binary"] as? String, let root = obj["root"] as? String else { return nil }
        let bank = obj["bank"] as? String ?? ""
        return JarvisLocation(binary: binary, root: root, bank: bank).checked
    }

    var checked: JarvisLocation? {
        guard binary.hasPrefix("/"), root.hasPrefix("/"), bank.isEmpty || bank.hasPrefix("/") else { return nil }
        var isDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: binary),
              FileManager.default.isExecutableFile(atPath: binary),
              FileManager.default.fileExists(atPath: root, isDirectory: &isDir), isDir.boolValue else { return nil }
        if !bank.isEmpty {
            var bankDir: ObjCBool = false
            if FileManager.default.fileExists(atPath: bank, isDirectory: &bankDir), bankDir.boolValue { return nil }
        }
        return self
    }
}

/// The reply field of a contacts op that did not run: whether Jarvis holds the contacts here.
public let jarvisOwnsContactsKey = "jarvis_owns_contacts"

/// Written after a contact import stored every value, so a later export of the
/// answer bank leaves those values out.
public enum ContactsMarker {
    public static let name = "contacts-copied"

    public static func exists(in directory: URL) -> Bool {
        FileManager.default.fileExists(atPath: directory.appendingPathComponent(name).path)
    }

    public static func write(in directory: URL) {
        let url = directory.appendingPathComponent(name)
        if FileManager.default.fileExists(atPath: url.path) { return }
        try? Data().write(to: url, options: .atomic)
        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
    }
}

/// One-time migration of legacy `jarvis.json` and `contacts-copied` from the
/// macOS App Group directory into Vani's Go CLI `stateDir`. Preserves strict
/// permissions (`0o700` directory, `0o600` files), never overwrites existing
/// files in `stateDir`, and never logs contact values or sensitive paths.
public enum JarvisMigration {
    private static let maxBytes = 8192

    public static func migrateIfNeeded(from storeDir: URL, to stateDir: URL) {
        guard storeDir.standardizedFileURL.path != stateDir.standardizedFileURL.path else { return }
        let fm = FileManager.default
        for name in [JarvisLocation.fileName, ContactsMarker.name] {
            let dst = stateDir.appendingPathComponent(name)
            if fm.fileExists(atPath: dst.path) { continue }
            let src = storeDir.appendingPathComponent(name)
            var isDir: ObjCBool = false
            guard fm.fileExists(atPath: src.path, isDirectory: &isDir), !isDir.boolValue else { continue }
            guard let data = try? Data(contentsOf: src), data.count <= maxBytes + 1 else { continue }
            try? fm.createDirectory(at: stateDir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
            try? fm.setAttributes([.posixPermissions: 0o700], ofItemAtPath: stateDir.path)
            writePrivateAtomically(data, to: dst)
        }
    }

    private static func writePrivateAtomically(_ data: Data, to target: URL) {
        let dir = target.deletingLastPathComponent()
        let tmp = dir.appendingPathComponent(".\(target.lastPathComponent).tmp-\(UUID().uuidString)")
        let fd = open(tmp.path, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC, 0o600)
        guard fd >= 0 else { return }
        var ok = true
        data.withUnsafeBytes { raw in
            guard let base = raw.baseAddress else { return }
            var written = 0
            while written < raw.count {
                let n = write(fd, base.advanced(by: written), raw.count - written)
                if n <= 0 { ok = false; break }
                written += n
            }
        }
        if ok {
            if fcntl(fd, F_FULLFSYNC) != 0 { _ = fsync(fd) }
        }
        if close(fd) != 0 { ok = false }
        guard ok, rename(tmp.path, target.path) == 0 else {
            unlink(tmp.path)
            return
        }
        let dirFd = open(dir.path, O_RDONLY | O_CLOEXEC)
        if dirFd >= 0 {
            if fcntl(dirFd, F_FULLFSYNC) != 0 { _ = fsync(dirFd) }
            close(dirFd)
        }
    }
}

extension Bank {
    /// Answer-bank keys the contact catalog used to live under.
    public static let contactAnswerKeys: Set<String> = [
        "first name", "last name", "email", "phone", "city", "country", "linkedin", "github", "website",
    ]

    public func omittingContactAnswers() -> Bank {
        var copy = self
        for key in Self.contactAnswerKeys { copy.answers.removeValue(forKey: key) }
        return copy
    }
}

/// The host op `contacts`. `request` is the JSON `vani contacts` reads.
public protocol ContactsRunning: Sendable {
    func run(_ request: [String: Any]) -> [String: Any]
}

extension DraftRunner {
    /// One `vani contacts` call. Jarvis discovery and validation are owned by the
    /// Go CLI (`vani contacts`). The reply may hold a contact value for the
    /// extension to write; this method does not log it.
    public func contacts(_ request: [String: Any]) -> [String: Any] {
        let data: Data
        do { data = try JSONSerialization.data(withJSONObject: request) } catch {
            return ["error": "the request is not a contacts request", "code": "E_BAD_REQUEST"]
        }
        let op = request["op"] as? String ?? ""
        let model = op == "choose"
        let extra = ["VANI_NO_KEYCHAIN": "1"]
        switch invoke(arguments: ["contacts"], input: data, timeout: model ? ContactsOp.chooseTimeout : ContactsOp.shortTimeout,
                      withDecisionKey: model, usesModel: model, extraEnvironment: extra) {
        case let .failure(f):
            return ["error": f.error ?? "jarvis serve did not answer", "code": f.code ?? "unavailable",
                    "status": "not_run", "note": "the check did not run"]
        case let .output(out):
            if let obj = try? JSONSerialization.jsonObject(with: out.stdout) as? [String: Any] { return obj }
            return ["error": "jarvis serve did not answer", "code": "unavailable", "status": "not_run", "note": "the check did not run"]
        }
    }
}

public struct ContactsClient: ContactsRunning {
    public var runner: DraftRunner
    public init(runner: DraftRunner) {
        self.runner = runner
    }
    public func run(_ request: [String: Any]) -> [String: Any] { runner.contacts(request) }
}

/// Validation, timeouts, and agent-side dispatch for the `contacts` XPC op.
/// Contact values are never logged.
public enum ContactsOp {
    /// Ceiling on an XPC contacts request (covers an import of catalog items).
    public static let maxRequestBytes = 128 * 1024
    public static let allowedOps: Set<String> = ["get", "put", "list", "choose", "import"]

    /// Subprocess budgets in `DraftRunner.contacts`.
    public static let shortTimeout: TimeInterval = 8
    public static let chooseTimeout: TimeInterval = 45

    /// XPC hop timeouts: cover `DraftRunner.contacts` plus the XPC hop.
    public static let shortXPCSeconds: TimeInterval = shortTimeout + 5
    public static let chooseXPCSeconds: TimeInterval = chooseTimeout + 5

    public static func xpcTimeout(for request: [String: Any]) -> TimeInterval {
        (request["op"] as? String) == "choose" ? chooseXPCSeconds : shortXPCSeconds
    }

    public static var unsupportedReply: [String: Any] {
        [
            "status": "not_run",
            "note": "the check did not run",
            "code": "unsupported",
            "error": "contacts are not available here",
        ]
    }

    /// Validates an untrusted XPC `contacts` payload and returns a clean JSON object
    /// containing only the allowed fields for the operation, or nil if invalid.
    public static func validatedRequest(from data: Data) -> [String: Any]? {
        guard !data.isEmpty, data.count <= maxRequestBytes else { return nil }
        guard let obj = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any],
              let op = obj["op"] as? String, allowedOps.contains(op) else { return nil }
        switch op {
        case "list":
            return ["op": "list"]
        case "get":
            guard let key = obj["key"] as? String, !key.isEmpty, key.utf8.count <= 256 else { return nil }
            return ["op": "get", "key": key]
        case "put":
            guard let key = obj["key"] as? String, !key.isEmpty, key.utf8.count <= 256,
                  let text = obj["text"] as? String, !text.isEmpty, text.count <= 10_000 else { return nil }
            return ["op": "put", "key": key, "text": text]
        case "choose":
            guard let label = obj["label"] as? String, !label.isEmpty, label.count <= 1000,
                  let kind = obj["kind"] as? String, kind.count <= 64 else { return nil }
            return ["op": "choose", "label": label, "kind": kind]
        case "import":
            guard let rawItems = obj["items"] as? [Any], rawItems.count <= 64 else { return nil }
            var items: [[String: String]] = []
            items.reserveCapacity(rawItems.count)
            for raw in rawItems {
                guard let item = raw as? [String: Any],
                      let key = item["key"] as? String, !key.isEmpty, key.utf8.count <= 256,
                      let text = item["text"] as? String, !text.isEmpty, text.count <= 10_000 else { return nil }
                items.append(["key": key, "text": text])
            }
            return ["op": "import", "items": items]
        default:
            return nil
        }
    }

    /// The agent's answer to one XPC `contacts` call: validates the payload, migrates
    /// legacy Jarvis files from `storeDir` into Vani's state directory if needed, and
    /// delegates Jarvis availability and execution to `vani contacts`.
    public static func agentReply(request data: Data, storeDir: URL, runner: () -> DraftRunner) -> (reply: Data?, error: String?) {
        guard let validated = validatedRequest(from: data) else {
            return (nil, "not a contacts request")
        }
        let r = runner()
        let stateURL = URL(fileURLWithPath: r.stateDir ?? VaniProcess.defaultStateDir, isDirectory: true)
        JarvisMigration.migrateIfNeeded(from: storeDir, to: stateURL)
        let replyObject = ContactsClient(runner: r).run(validated)
        guard let out = try? JSONSerialization.data(withJSONObject: replyObject) else {
            return (nil, "the reply could not be encoded")
        }
        return (out, nil)
    }
}

/// Safari's route: the agent runs `vani contacts`. An agent that is not running, or predates
/// this call, answers `status: "not_run"` with its error code.
extension XPCAgentClient: ContactsRunning {
    public func run(_ request: [String: Any]) -> [String: Any] {
        let data: Data
        do { data = try JSONSerialization.data(withJSONObject: request) } catch {
            return ["error": "the request is not a contacts request", "code": "E_BAD_REQUEST"]
        }
        let r = call(timeout: ContactsOp.xpcTimeout(for: request)) { agent, done, box in
            agent.contacts(request: data) { replyData, error in
                if let replyData { box.set(["reply": replyData]) } else { box.set(["error": error ?? "the agent sent no result"]) }
                done.signal()
            }
        }
        if let replyData = r["reply"] as? Data,
           let obj = try? JSONSerialization.jsonObject(with: replyData) as? [String: Any] {
            return obj
        }
        return [
            "status": "not_run",
            "note": "the check did not run",
            "code": r["code"] as? String ?? "unavailable",
            "error": r["error"] as? String ?? "the Vani Apply agent did not answer",
        ]
    }
}
