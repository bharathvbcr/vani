import Foundation
import Security

/// Wire request for the signed Keychain broker hosted by `vani-apply-agent`.
/// Secrets are carried in the JSON body (over XPC or stdin), never in argv or logs.
public struct KeychainBrokerRequest: Codable, Equatable, Sendable {
    public var op: String       // "get" | "set" | "delete" | "exists"
    public var service: String
    public var account: String
    public var value: String?

    public init(op: String, service: String, account: String, value: String? = nil) {
        self.op = op
        self.service = service
        self.account = account
        self.value = value
    }
}

/// Wire reply from the signed Keychain broker. Errors never carry secret values.
public struct KeychainBrokerResponse: Codable, Equatable, Sendable {
    public var ok: Bool
    public var value: String?
    public var exists: Bool?
    public var code: String?    // "not_found" | "denied" | "invalid" | "disabled"
    public var error: String?

    public init(ok: Bool, value: String? = nil, exists: Bool? = nil, code: String? = nil, error: String? = nil) {
        self.ok = ok
        self.value = value
        self.exists = exists
        self.code = code
        self.error = error
    }
}

/// Centralized Data Protection Keychain broker using shared access group
/// `HAUHVD8M37.dev.vbcr.vani` (`AppGroup.identifier`).
///
/// Storing items in the Data Protection Keychain keyed by access group instead of
/// legacy login-keychain per-binary ACLs allows credentials to survive Sparkle
/// updates and Developer ID re-signing without prompting the user again.
/// Existing items in the legacy login keychain are read and migrated on first access.
public enum KeychainBroker {
    public static let accessGroup = AppGroup.identifier
    public static let maxRequestBytes = 16 * 1024

    /// Services the broker is allowed to read or check.
    public static let readableServices: Set<String> = [
        "vani",
        Keychain.openRouterService,
        Keychain.subqService,
        Keychain.geminiService,
        Keychain.adzunaService,
        "himalayas-api-key",
        Keychain.anthropicService,
    ]

    /// Services the broker is allowed to write or delete.
    public static let writableServices: Set<String> = [
        "vani",
        Keychain.openRouterService,
        Keychain.subqService,
        Keychain.geminiService,
    ]

    /// True when `VANI_NO_KEYCHAIN=1` is set in the process environment.
    public static var isDisabledByEnvironment: Bool {
        ProcessInfo.processInfo.environment["VANI_NO_KEYCHAIN"] == "1"
    }

    /// Handles a serialized JSON `KeychainBrokerRequest` and returns a serialized
    /// JSON `KeychainBrokerResponse`. Runs inside the signed `vani-apply-agent`
    /// process (or in-process in the signed app when the agent is not yet registered).
    public static func handle(requestData: Data) -> Data {
        let reply = handleResponse(requestData: requestData)
        return (try? JSONEncoder().encode(reply))
            ?? Data("{\"ok\":false,\"code\":\"invalid\",\"error\":\"encode failed\"}".utf8)
    }

    public static func handleResponse(requestData: Data) -> KeychainBrokerResponse {
        if isDisabledByEnvironment {
            return KeychainBrokerResponse(ok: false, code: "disabled", error: "Keychain disabled by VANI_NO_KEYCHAIN=1")
        }
        guard !requestData.isEmpty, requestData.count <= maxRequestBytes else {
            return KeychainBrokerResponse(ok: false, code: "invalid", error: "request size out of bounds")
        }
        guard let req = try? JSONDecoder().decode(KeychainBrokerRequest.self, from: requestData) else {
            return KeychainBrokerResponse(ok: false, code: "invalid", error: "malformed broker request")
        }
        return execute(req)
    }

    public static func execute(_ req: KeychainBrokerRequest) -> KeychainBrokerResponse {
        if isDisabledByEnvironment {
            return KeychainBrokerResponse(ok: false, code: "disabled", error: "Keychain disabled by VANI_NO_KEYCHAIN=1")
        }
        guard !req.service.isEmpty, req.service.utf8.count <= 128,
              !req.account.isEmpty, req.account.utf8.count <= 128 else {
            return KeychainBrokerResponse(ok: false, code: "invalid", error: "service and account are required")
        }

        switch req.op {
        case "get":
            guard readableServices.contains(req.service) else {
                return KeychainBrokerResponse(ok: false, code: "invalid", error: "service \(req.service) is not allowlisted")
            }
            return get(service: req.service, account: req.account)
        case "exists":
            guard readableServices.contains(req.service) else {
                return KeychainBrokerResponse(ok: false, code: "invalid", error: "service \(req.service) is not allowlisted")
            }
            return exists(service: req.service, account: req.account)
        case "set":
            guard writableServices.contains(req.service) else {
                return KeychainBrokerResponse(ok: false, code: "invalid", error: "service \(req.service) is not writable")
            }
            guard let val = req.value, !val.isEmpty, val.utf8.count <= Keychain.maxModelKeyBytes else {
                return KeychainBrokerResponse(ok: false, code: "invalid", error: "value is empty or exceeds limit")
            }
            return set(service: req.service, account: req.account, value: val)
        case "delete":
            guard writableServices.contains(req.service) else {
                return KeychainBrokerResponse(ok: false, code: "invalid", error: "service \(req.service) is not writable")
            }
            return delete(service: req.service, account: req.account)
        default:
            return KeychainBrokerResponse(ok: false, code: "invalid", error: "unknown broker op")
        }
    }

    /// Routes a request through the signed XPC `vani-apply-agent` first, falling
    /// back to direct Data Protection Keychain access in the current signed process
    /// if the agent is unreachable.
    public static func send(_ req: KeychainBrokerRequest, client: XPCAgentClient = XPCAgentClient()) -> KeychainBrokerResponse {
        if isDisabledByEnvironment {
            return KeychainBrokerResponse(ok: false, code: "disabled", error: "Keychain disabled by VANI_NO_KEYCHAIN=1")
        }
        if let data = try? JSONEncoder().encode(req),
           let replyData = client.keychainOp(request: data),
           let decoded = try? JSONDecoder().decode(KeychainBrokerResponse.self, from: replyData) {
            return decoded
        }
        return execute(req)
    }

    // MARK: - Data Protection Keychain operations (with legacy login-keychain migration)

    private static func dpBaseQuery(service: String, account: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecAttrAccessGroup as String: accessGroup,
            kSecUseDataProtectionKeychain as String: true,
        ]
    }

    private static func legacyBaseQuery(service: String, account: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
    }

    private static func get(service: String, account: String) -> KeychainBrokerResponse {
        var dpQuery = dpBaseQuery(service: service, account: account)
        dpQuery[kSecReturnData as String] = true
        dpQuery[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: CFTypeRef?
        let dpStatus = SecItemCopyMatching(dpQuery as CFDictionary, &out)
        if dpStatus == errSecSuccess, let data = out as? Data, let str = String(data: data, encoding: .utf8) {
            return KeychainBrokerResponse(ok: true, value: str.trimmingCharacters(in: .whitespacesAndNewlines))
        }
        if dpStatus != errSecItemNotFound && dpStatus != errSecMissingEntitlement {
            return KeychainBrokerResponse(ok: false, code: "denied", error: "Keychain refused access to \(service) (status \(dpStatus))")
        }

        // Legacy login keychain fallback + automatic best-effort migration into Data Protection Keychain.
        var legacyQuery = legacyBaseQuery(service: service, account: account)
        legacyQuery[kSecReturnData as String] = true
        legacyQuery[kSecMatchLimit as String] = kSecMatchLimitOne
        var legacyOut: CFTypeRef?
        let legacyStatus = SecItemCopyMatching(legacyQuery as CFDictionary, &legacyOut)
        switch legacyStatus {
        case errSecSuccess:
            guard let data = legacyOut as? Data, let str = String(data: data, encoding: .utf8) else {
                return KeychainBrokerResponse(ok: false, code: "not_found", error: "item not found")
            }
            let trimmed = str.trimmingCharacters(in: .whitespacesAndNewlines)
            if dpStatus == errSecItemNotFound && writableServices.contains(service) {
                // Only add if still absent so migration never overwrites a concurrent save.
                _ = addDataProtectionIfAbsent(service: service, account: account, value: trimmed)
            }
            return KeychainBrokerResponse(ok: true, value: trimmed)
        case errSecItemNotFound:
            return KeychainBrokerResponse(ok: false, code: "not_found", error: "item not found")
        default:
            return KeychainBrokerResponse(ok: false, code: "denied", error: "Keychain refused access to \(service) (status \(legacyStatus))")
        }
    }

    private static func exists(service: String, account: String) -> KeychainBrokerResponse {
        var dpQuery = dpBaseQuery(service: service, account: account)
        dpQuery[kSecReturnAttributes as String] = true
        dpQuery[kSecMatchLimit as String] = kSecMatchLimitOne
        var out: CFTypeRef?
        let dpStatus = SecItemCopyMatching(dpQuery as CFDictionary, &out)
        if dpStatus == errSecSuccess {
            return KeychainBrokerResponse(ok: true, exists: true)
        }
        if dpStatus != errSecItemNotFound && dpStatus != errSecMissingEntitlement {
            return KeychainBrokerResponse(ok: false, code: "denied", error: "Keychain check failed (status \(dpStatus))")
        }

        var legacyQuery = legacyBaseQuery(service: service, account: account)
        legacyQuery[kSecReturnAttributes as String] = true
        legacyQuery[kSecMatchLimit as String] = kSecMatchLimitOne
        var legacyOut: CFTypeRef?
        let legacyStatus = SecItemCopyMatching(legacyQuery as CFDictionary, &legacyOut)
        switch legacyStatus {
        case errSecSuccess:
            return KeychainBrokerResponse(ok: true, exists: true)
        case errSecItemNotFound:
            return KeychainBrokerResponse(ok: true, exists: false)
        default:
            return KeychainBrokerResponse(ok: false, code: "denied", error: "Keychain check failed (status \(legacyStatus))")
        }
    }

    private static func set(service: String, account: String, value: String) -> KeychainBrokerResponse {
        let dpStatus = writeDataProtection(service: service, account: account, value: value)
        if dpStatus == errSecSuccess {
            return KeychainBrokerResponse(ok: true)
        }
        // In unsigned test hosts without keychain-access-groups entitlement, fall back to login keychain.
        if dpStatus == errSecMissingEntitlement {
            let match = legacyBaseQuery(service: service, account: account)
            let data = Data(value.utf8)
            var status = SecItemUpdate(match as CFDictionary, [kSecValueData as String: data] as CFDictionary)
            if status == errSecItemNotFound {
                var add = match
                add[kSecValueData as String] = data
                add[kSecAttrLabel as String] = service
                status = SecItemAdd(add as CFDictionary, nil)
            }
            if status == errSecSuccess {
                return KeychainBrokerResponse(ok: true)
            }
            return KeychainBrokerResponse(ok: false, code: "denied", error: "The Keychain refused to save \(service) (status \(status))")
        }
        return KeychainBrokerResponse(ok: false, code: "denied", error: "The Keychain refused to save \(service) (status \(dpStatus))")
    }

    private static func addDataProtectionIfAbsent(service: String, account: String, value: String) -> OSStatus {
        var add = dpBaseQuery(service: service, account: account)
        add[kSecValueData as String] = Data(value.utf8)
        add[kSecAttrLabel as String] = service
        add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        return SecItemAdd(add as CFDictionary, nil)
    }

    private static func writeDataProtection(service: String, account: String, value: String) -> OSStatus {
        let match = dpBaseQuery(service: service, account: account)
        let data = Data(value.utf8)
        var status = SecItemUpdate(match as CFDictionary, [kSecValueData as String: data] as CFDictionary)
        if status == errSecItemNotFound {
            var add = match
            add[kSecValueData as String] = data
            add[kSecAttrLabel as String] = service
            add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
            status = SecItemAdd(add as CFDictionary, nil)
            if status == errSecDuplicateItem {
                status = SecItemUpdate(match as CFDictionary, [kSecValueData as String: data] as CFDictionary)
            }
        }
        return status
    }

    private static func delete(service: String, account: String) -> KeychainBrokerResponse {
        let dpStatus = SecItemDelete(dpBaseQuery(service: service, account: account) as CFDictionary)
        let legacyStatus = SecItemDelete(legacyBaseQuery(service: service, account: account) as CFDictionary)
        let dpOk = dpStatus == errSecSuccess || dpStatus == errSecItemNotFound || dpStatus == errSecMissingEntitlement
        let legacyOk = legacyStatus == errSecSuccess || legacyStatus == errSecItemNotFound
        if dpOk && legacyOk {
            return KeychainBrokerResponse(ok: true)
        }
        let code = !dpOk ? dpStatus : legacyStatus
        return KeychainBrokerResponse(ok: false, code: "denied", error: "The Keychain refused to remove \(service) (status \(code))")
    }
}
