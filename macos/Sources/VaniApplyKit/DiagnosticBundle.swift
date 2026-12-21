import Foundation

/// Runs `vani support bundle --diagnostic-stdin --json` on an assembled diagnostic
/// capture payload. Direct in the Chrome native host; routed over XPC to the
/// login agent from Safari's sandboxed app extension.
public protocol DiagnosticBundleBackend: Sendable {
    func exportDiagnosticBundle(payload: Data) throws -> Data
}

/// Always refuses diagnostic export with `error` (used when `draft-settings.json`
/// is unreadable so nothing silently falls back to default config/state).
public struct RefusingDiagnosticBundleBackend: DiagnosticBundleBackend {
    public let error: BankError
    public init(error: BankError) { self.error = error }
    public func exportDiagnosticBundle(payload: Data) throws -> Data { throw error }
}

/// Direct `vani support bundle --diagnostic-stdin --json` client.
public struct DiagnosticBundleClient: DiagnosticBundleBackend {
    public static let timeout: TimeInterval = 30
    public static let maxOutputBytes = 256 * 1024

    public let vaniBinary: URL
    public let configPath: String?
    public let stateDir: String?
    public let timeout: TimeInterval
    public let jarvis: JarvisLocation.State

    public init(vaniBinary: URL, configPath: String? = nil, stateDir: String? = nil,
                timeout: TimeInterval = DiagnosticBundleClient.timeout,
                jarvis: JarvisLocation.State = .absent) {
        self.vaniBinary = vaniBinary
        self.configPath = configPath
        self.stateDir = stateDir
        self.timeout = timeout
        self.jarvis = jarvis
    }

    public func exportDiagnosticBundle(payload: Data) throws -> Data {
        guard !payload.isEmpty, payload.count <= DiagnosticBundleStaging.maxAssembledPayloadBytes else {
            throw BankError("diagnostic payload size out of bounds", code: "bad_request")
        }
        var env = VaniProcess.environment(configPath: configPath, stateDir: stateDir)
        switch jarvis {
        case .absent:
            break
        case .configured(let loc):
            env["VANI_JARVIS_BINARY"] = loc.binary
            env["VANI_JARVIS_ROOT"] = loc.root
            if !loc.bank.isEmpty {
                env["VANI_JARVIS_BANK"] = loc.bank
            }
        case .broken(let reason):
            throw BankError("Jarvis is configured but unusable: \(reason)", code: "E_DIAGNOSTIC_SCREEN")
        }

        let outcome = VaniProcess.run(
            vaniBinary,
            arguments: ["support", "bundle", "--diagnostic-stdin", "--json"],
            environment: env,
            input: payload,
            timeout: timeout,
            maxOutputBytes: Self.maxOutputBytes
        )
        if let err = outcome.launchError {
            throw BankError(err, code: "diagnostic")
        }
        if outcome.timedOut {
            throw BankError("vani support bundle timed out after \(Int(timeout)) s", code: "timeout")
        }
        if outcome.truncated {
            throw BankError("vani support bundle reply exceeded \(Self.maxOutputBytes) bytes", code: "diagnostic")
        }
        if outcome.status != 0 {
            if let obj = (try? JSONSerialization.jsonObject(with: outcome.stdout)) as? [String: Any],
               let msg = obj["error"] as? String, !msg.isEmpty {
                let code = obj["code"] as? String ?? "diagnostic"
                throw BankError(msg, code: code)
            }
            let code = outcome.status.map { String($0) } ?? "unknown"
            throw BankError("vani support bundle exited with status \(code)", code: "diagnostic")
        }
        return outcome.stdout
    }
}

/// Disk-backed chunk staging for `diagnosticBundleChunk` / `diagnosticBundleFinish`.
/// Necessary because per-message transports (Safari appex, Chrome one-shot fallback)
/// do not share in-process memory across chunks. Staging directories live under
/// `<storeDir>/diag-staging/<uploadId>` with 0700/0600 permissions, are bounded in
/// size and chunk count, and are always deleted on finish or stale sweep.
public enum DiagnosticBundleStaging {
    public static let maxUploadIdLength = 64
    public static let maxChunkBytes = 512 * 1024
    public static let maxChunkCount = 16
    public static let maxTotalBytes = 2 * 1024 * 1024
    /// Room for the assembled capture JSON plus bank identifying words injected on finish.
    public static let maxAssembledPayloadBytes = maxTotalBytes + 256 * 1024
    public static let staleAgeSeconds: TimeInterval = 600
    public static let stagingDirName = "diag-staging"

    private static let uploadIdAllowed = CharacterSet(charactersIn: "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-")

    public static func checkedUploadId(_ raw: Any?) -> String? {
        guard let s = raw as? String, !s.isEmpty, s.count <= maxUploadIdLength,
              s.unicodeScalars.allSatisfy({ uploadIdAllowed.contains($0) }) else { return nil }
        return s
    }

    public static func stageChunk(in storeDir: URL, uploadId: String, chunkIndex: Int,
                                  chunkCount: Int, chunk: String) throws -> [String: Any] {
        guard checkedUploadId(uploadId) != nil else {
            throw BankError("diagnosticBundleChunk needs a valid uploadId", code: "bad_request")
        }
        guard chunkCount >= 1, chunkCount <= maxChunkCount else {
            throw BankError("chunkCount must be between 1 and \(maxChunkCount)", code: "bad_request")
        }
        guard chunkIndex >= 0, chunkIndex < chunkCount else {
            throw BankError("chunkIndex out of range", code: "bad_request")
        }
        let chunkData = Data(chunk.utf8)
        guard chunkData.count <= maxChunkBytes else {
            throw BankError("chunk exceeds \(maxChunkBytes) bytes", code: "too_large")
        }

        let root = storeDir.appendingPathComponent(stagingDirName, isDirectory: true)
        sweepStale(in: root)

        let uploadDir = root.appendingPathComponent(uploadId, isDirectory: true)
        try FileManager.default.createDirectory(at: uploadDir, withIntermediateDirectories: true,
                                                attributes: [.posixPermissions: 0o700])
        _ = chmod(root.path, 0o700)
        _ = chmod(uploadDir.path, 0o700)

        let existingBytes = totalStagedBytes(in: uploadDir, excluding: chunkIndex)
        guard existingBytes + chunkData.count <= maxTotalBytes else {
            throw BankError("diagnostic capture exceeds \(maxTotalBytes) bytes", code: "too_large")
        }

        let partURL = uploadDir.appendingPathComponent("\(chunkIndex).part")
        try chunkData.write(to: partURL, options: .atomic)
        _ = chmod(partURL.path, 0o600)

        return [
            "ok": true,
            "uploadId": uploadId,
            "chunkIndex": chunkIndex,
            "chunkCount": chunkCount,
        ]
    }

    /// Reassembles all chunks for `uploadId`, injects identifying words from the local
    /// answer bank (in-memory only), and deletes the staging directory before returning.
    public static func assembleAndClean(in storeDir: URL, uploadId: String,
                                        chunkCount: Int, bank: Bank) throws -> Data {
        guard checkedUploadId(uploadId) != nil else {
            throw BankError("diagnosticBundleFinish needs a valid uploadId", code: "bad_request")
        }
        guard chunkCount >= 1, chunkCount <= maxChunkCount else {
            throw BankError("chunkCount must be between 1 and \(maxChunkCount)", code: "bad_request")
        }
        let root = storeDir.appendingPathComponent(stagingDirName, isDirectory: true)
        let uploadDir = root.appendingPathComponent(uploadId, isDirectory: true)
        defer {
            try? FileManager.default.removeItem(at: uploadDir)
            sweepStale(in: root)
        }

        var combined = Data()
        for i in 0..<chunkCount {
            let partURL = uploadDir.appendingPathComponent("\(i).part")
            guard FileManager.default.fileExists(atPath: partURL.path) else {
                throw BankError("missing diagnostic chunk \(i) of \(chunkCount)", code: "bad_request")
            }
            let part = try Data(contentsOf: partURL)
            combined.append(part)
            guard combined.count <= maxTotalBytes else {
                throw BankError("diagnostic capture exceeds \(maxTotalBytes) bytes", code: "too_large")
            }
        }

        guard var obj = (try? JSONSerialization.jsonObject(with: combined)) as? [String: Any] else {
            throw BankError("diagnostic payload is not a JSON object", code: "bad_request")
        }
        let words = bankIdentifyingWords(from: bank)
        if !words.isEmpty {
            obj["bank_identifying_words"] = words
        }
        return try JSONSerialization.data(withJSONObject: obj)
    }

    /// Extracts personal/identifying values from the local answer bank for fail-closed
    /// screening inside `vani support bundle --diagnostic-stdin`. Never persisted or logged.
    public static func bankIdentifyingWords(from bank: Bank) -> [String] {
        var seen = Set<String>()
        var out: [String] = []
        for answer in bank.answers.values {
            guard isIdentifyingAnswer(answer) else { continue }
            for raw in answer.value {
                let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
                guard trimmed.count >= 3 else { continue }
                let lower = trimmed.lowercased()
                if seen.insert(lower).inserted {
                    out.append(trimmed)
                }
            }
        }
        return out
    }

    private static let identifyingKeyTokens: [String] = [
        "name", "email", "mail", "phone", "mobile", "tel", "address", "street",
        "linkedin", "github", "gitlab", "website", "portfolio", "twitter", "handle",
        "username", "referral", "emergency",
    ]

    private static func isIdentifyingAnswer(_ answer: Answer) -> Bool {
        if answer.kind == .email || answer.kind == .tel || answer.kind == .url {
            return true
        }
        let haystack = ([answer.key] + answer.labels).joined(separator: " ").lowercased()
        for tok in identifyingKeyTokens where haystack.contains(tok) {
            return true
        }
        return false
    }

    private static func totalStagedBytes(in uploadDir: URL, excluding index: Int) -> Int {
        guard let items = try? FileManager.default.contentsOfDirectory(at: uploadDir, includingPropertiesForKeys: [.fileSizeKey]) else {
            return 0
        }
        let skipName = "\(index).part"
        var total = 0
        for item in items where item.lastPathComponent != skipName {
            let size = (try? item.resourceValues(forKeys: [.fileSizeKey]).fileSize) ?? 0
            total += size
        }
        return total
    }

    private static func sweepStale(in root: URL) {
        guard let entries = try? FileManager.default.contentsOfDirectory(
            at: root,
            includingPropertiesForKeys: [.contentModificationDateKey]
        ) else { return }
        let cutoff = Date().addingTimeInterval(-staleAgeSeconds)
        for entry in entries {
            let mod = (try? entry.resourceValues(forKeys: [.contentModificationDateKey]).contentModificationDate) ?? .distantPast
            if mod < cutoff {
                try? FileManager.default.removeItem(at: entry)
            }
        }
    }
}

/// Safari's route: diagnostic export runs in the login agent over XPC.
extension XPCAgentClient: DiagnosticBundleBackend {
    public func exportDiagnosticBundle(payload: Data) throws -> Data {
        let r = call(timeout: Self.ingestCallTimeout) { agent, done, box in
            agent.exportDiagnosticBundle(payload: payload) { data, error in
                if let data {
                    box.set(["reply": data])
                } else {
                    box.set(["error": error ?? "the agent sent no result"])
                }
                done.signal()
            }
        }
        guard let data = r["reply"] as? Data else {
            throw BankError(r["error"] as? String ?? "the agent sent no result", code: r["code"] as? String ?? "diagnostic")
        }
        return data
    }
}
