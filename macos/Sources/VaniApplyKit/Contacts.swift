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

    /// Tri-state result of loading Jarvis configuration from the environment and store directory.
    /// A broken configuration must never collapse into `.absent` so model-backed callers fail closed.
    public enum State: Equatable, Sendable {
        /// Jarvis is not configured here (`VANI_JARVIS_*` unset, no `jarvis.json`, no `contacts-copied` marker).
        case absent
        /// Jarvis is configured and passed validation.
        case configured(JarvisLocation)
        /// Jarvis was configured (env vars, `jarvis.json`, or `contacts-copied` marker) but is unusable.
        /// The reason never includes raw contact values or file contents.
        case broken(String)

        public var location: JarvisLocation? {
            if case let .configured(loc) = self { return loc }
            return nil
        }

        /// Whether Jarvis owns contacts here (either configured or configured-and-broken).
        public var ownsContacts: Bool {
            switch self {
            case .absent: return false
            case .configured, .broken: return true
            }
        }
    }

    /// Loads Jarvis configuration from `VANI_JARVIS_*` environment variables, `jarvis.json` in
    /// `directory`, and `ContactsMarker`. Any configured source that fails validation returns
    /// `.broken` so model launches fail closed instead of dropping PII containment.
    public static func load(from directory: URL, environment: [String: String] = ProcessInfo.processInfo.environment,
                            demo: DemoRoot? = DemoMode.root) -> State {
        if demo != nil { return .absent }
        let envBinary = environment["VANI_JARVIS_BINARY"] ?? ""
        let envRoot = environment["VANI_JARVIS_ROOT"] ?? ""
        let envBank = environment["VANI_JARVIS_BANK"] ?? ""
        if !envBinary.isEmpty || !envRoot.isEmpty || !envBank.isEmpty {
            let loc = JarvisLocation(binary: envBinary, root: envRoot, bank: envBank)
            if let reason = loc.validationError {
                return .broken(reason)
            }
            return .configured(loc)
        }
        let file = directory.appendingPathComponent(fileName)
        switch PathProbe.leaf(file) {
        case .absent:
            break
        case .danglingLink:
            return .broken("\(fileName) is a link to a missing file")
        case .notRegular, .unavailable:
            return .broken("\(fileName) cannot be read")
        case .regular(let bytes) where bytes > 8192:
            return .broken("\(fileName) is larger than 8192 bytes")
        case .regular:
            let data: Data
            do { data = try Data(contentsOf: file) } catch let e as CocoaError where e.code == .fileReadNoSuchFile && PathProbe.isAbsent(file) {
                break
            } catch {
                return .broken("\(fileName) cannot be read")
            }
            guard data.count <= 8192 else {
                return .broken("\(fileName) is larger than 8192 bytes")
            }
            guard let obj = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any] else {
                return .broken("\(fileName) is not a valid JSON object")
            }
            guard let binary = obj["binary"] as? String, let root = obj["root"] as? String else {
                return .broken("\(fileName) is missing binary or root")
            }
            if let rawBank = obj["bank"], !(rawBank is String) {
                return .broken("\(fileName) has an invalid bank field")
            }
            let bank = obj["bank"] as? String ?? ""
            let loc = JarvisLocation(binary: binary, root: root, bank: bank)
            if let reason = loc.validationError {
                return .broken(reason)
            }
            return .configured(loc)
        }
        if ContactsMarker.exists(in: directory) {
            return .broken("contacts were copied to Jarvis (\(ContactsMarker.name) is present) but \(fileName) is missing")
        }
        return .absent
    }

    var validationError: String? {
        guard !binary.isEmpty, !root.isEmpty else {
            return "jarvis binary and root must be set"
        }
        guard binary.hasPrefix("/"), root.hasPrefix("/"), bank.isEmpty || bank.hasPrefix("/") else {
            return "jarvis paths must be absolute"
        }
        var binIsDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: binary, isDirectory: &binIsDir), !binIsDir.boolValue,
              FileManager.default.isExecutableFile(atPath: binary) else {
            return "jarvis executable is missing or not executable"
        }
        var rootIsDir: ObjCBool = false
        guard FileManager.default.fileExists(atPath: root, isDirectory: &rootIsDir), rootIsDir.boolValue else {
            return "jarvis root directory is missing"
        }
        if !bank.isEmpty {
            var bankDir: ObjCBool = false
            if FileManager.default.fileExists(atPath: bank, isDirectory: &bankDir), bankDir.boolValue {
                return "jarvis bank path must not be a directory"
            }
        }
        return nil
    }

    var checked: JarvisLocation? {
        validationError == nil ? self : nil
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

extension Bank {
    /// Answer-bank keys the contact catalog used to live under.
    public static let contactAnswerKeys: Set<String> = [
        "first name", "last name", "email", "phone", "city", "country", "linkedin", "github", "website",
    ]

    /// Maps answer-bank contact keys to their Jarvis catalog keys.
    public static let jarvisKeyByAnswerKey: [String: String] = [
        "first name": "given_name",
        "last name": "family_name",
        "email": "email",
        "phone": "phone",
        "city": "city",
        "country": "country",
        "linkedin": "linkedin",
        "github": "github",
        "website": "website",
    ]

    public func omittingContactAnswers() -> Bank {
        var copy = self
        for key in Self.contactAnswerKeys { copy.answers.removeValue(forKey: key) }
        return copy
    }

    /// Whether a Jarvis `get` reply says the contact was never stored, which is a complete answer for an export.
    /// Every other reply without text (not run, unavailable, unsupported, an error, no object at all) is not.
    public static func contactNeverStored(_ reply: [String: Any]) -> Bool {
        if reply["status"] as? String == "missing" { return true }
        if let message = reply["error"] as? String, message.contains("not stored") { return true }
        return false
    }

    /// Returns a copy of this bank with migrated Jarvis contact values merged in under their answer-bank keys.
    public func mergingContacts(_ contacts: [String: String], now: String = isoNow()) -> Bank {
        var copy = self
        for (answerKey, value) in contacts where !value.isEmpty {
            copy.answers[answerKey] = Answer(
                key: answerKey,
                labels: [answerKey],
                kind: .text,
                value: [value],
                sensitivity: .standard,
                signatures: [],
                uses: 1,
                fills: 0,
                updatedAt: now,
                review: false
            )
        }
        return copy
    }
}

/// The host op `contacts`. `request` is the JSON `vani contacts` reads.
public protocol ContactsRunning: Sendable {
    func run(_ request: [String: Any]) -> [String: Any]
}

extension DraftRunner {
    /// One `vani contacts` call. The reply may hold a contact value for the
    /// extension to write; this method does not log it.
    public func contacts(_ request: [String: Any], jarvis: JarvisLocation, timeout: TimeInterval? = nil) -> [String: Any] {
        let notRun: [String: Any] = ["status": "not_run", "note": "the check did not run", "code": "unavailable", "failure_scope": "host"]
        guard jarvis.checked != nil else {
            var out = notRun
            out["error"] = "jarvis serve is not configured"
            return out
        }
        let data: Data
        do { data = try JSONSerialization.data(withJSONObject: request) } catch {
            return ["error": "the request is not a contacts request", "code": "E_BAD_REQUEST"]
        }
        let op = request["op"] as? String ?? ""
        let model = op == "choose"
        var extra = [
            "VANI_JARVIS_BINARY": jarvis.binary,
            "VANI_JARVIS_ROOT": jarvis.root,
            "VANI_NO_KEYCHAIN": "1",
        ]
        if !jarvis.bank.isEmpty { extra["VANI_JARVIS_BANK"] = jarvis.bank }
        switch invoke(arguments: ["contacts"], input: data, timeout: timeout ?? (model ? ContactsOp.chooseTimeout : ContactsOp.shortTimeout),
                      withDecisionKey: model, usesModel: model, extraEnvironment: extra) {
        case let .failure(f):
            let scope = (model && f.code == "timeout") ? "model" : "host"
            return ["error": f.error ?? "jarvis serve did not answer", "code": f.code ?? "unavailable",
                    "status": "not_run", "note": "the check did not run", "failure_scope": scope]
        case let .output(out):
            if let obj = try? JSONSerialization.jsonObject(with: out.stdout) as? [String: Any] { return obj }
            return ["error": "jarvis serve did not answer", "code": "unavailable", "status": "not_run",
                    "note": "the check did not run", "failure_scope": "host"]
        }
    }
}

public struct ContactsClient: ContactsRunning {
    public var runner: DraftRunner
    public var jarvis: JarvisLocation
    public init(runner: DraftRunner, jarvis: JarvisLocation) {
        self.runner = runner
        self.jarvis = jarvis
    }
    public func run(_ request: [String: Any]) -> [String: Any] { runner.contacts(request, jarvis: jarvis) }
}

public struct RefusingContactsClient: ContactsRunning {
    public var reason: String
    public init(reason: String) {
        self.reason = reason
    }
    public func run(_ request: [String: Any]) -> [String: Any] {
        var reply = ContactsOp.unavailableReply(reason: reason)
        reply[jarvisOwnsContactsKey] = true
        return reply
    }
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
            "failure_scope": "host",
        ]
    }

    public static func unavailableReply(reason: String) -> [String: Any] {
        [
            "status": "not_run",
            "note": "the check did not run",
            "code": "unavailable",
            "error": "Jarvis is configured but unusable (\(reason))",
            "failure_scope": "host",
        ]
    }

    /// Direct `ContactsRunning` backend for `storeDir`:
    /// - `.absent` returns `nil` so the caller reports `code: "unsupported"`.
    /// - `.configured` runs `ContactsClient`.
    /// - `.broken` refuses with `code: "unavailable"` and `jarvis_owns_contacts: true`.
    public static func client(for storeDir: URL, runner: DraftRunner,
                              environment: [String: String] = ProcessInfo.processInfo.environment) -> ContactsRunning? {
        switch JarvisLocation.load(from: storeDir, environment: environment) {
        case .absent:
            return nil
        case let .configured(jarvis):
            return ContactsClient(runner: runner, jarvis: jarvis)
        case let .broken(reason):
            return RefusingContactsClient(reason: reason)
        }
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

    /// The agent's answer to one XPC `contacts` call: validates the payload, loads Jarvis
    /// from `storeDir`, and runs `ContactsClient` when configured. Unconfigured Jarvis
    /// answers `code: "unsupported"` so the caller can cache the negative reply; a broken
    /// Jarvis answers `code: "unavailable"` with `jarvis_owns_contacts: true` so the caller
    /// does not treat it as absent.
    public static func agentReply(request data: Data, storeDir: URL,
                                  environment: [String: String] = ProcessInfo.processInfo.environment,
                                  runner: () -> DraftRunner) -> (reply: Data?, error: String?) {
        guard let validated = validatedRequest(from: data) else {
            return (nil, "not a contacts request")
        }
        let replyObject: [String: Any]
        switch JarvisLocation.load(from: storeDir, environment: environment) {
        case .absent:
            replyObject = unsupportedReply
        case let .configured(jarvis):
            replyObject = ContactsClient(runner: runner(), jarvis: jarvis).run(validated)
        case let .broken(reason):
            var reply = unavailableReply(reason: reason)
            reply[jarvisOwnsContactsKey] = true
            replyObject = reply
        }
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
            "failure_scope": "host",
        ]
    }
}
