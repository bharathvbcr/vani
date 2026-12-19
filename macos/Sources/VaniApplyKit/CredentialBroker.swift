import Foundation
import LocalAuthentication
import Security

/// Strict parser for exact ATS web origins (`scheme://host` or `scheme://host:port` for non-default ports).
/// Rejects paths, trailing slashes, queries, fragments, userinfo, and non-http(s) schemes.
public enum CanonicalOrigin {
    public static let maxBytes = 256

    public static func parse(_ raw: String) -> String? {
        guard !raw.isEmpty, raw.utf8.count <= maxBytes else { return nil }
        guard raw.unicodeScalars.allSatisfy({ $0.value > 0x20 && $0.value < 0x7F }) else { return nil }
        guard let comps = URLComponents(string: raw),
              let scheme = comps.scheme?.lowercased(),
              scheme == "http" || scheme == "https",
              let host = comps.host?.lowercased(), !host.isEmpty,
              comps.user == nil, comps.password == nil,
              comps.path.isEmpty, comps.query == nil, comps.fragment == nil else {
            return nil
        }
        let defaultPort = (scheme == "https") ? 443 : 80
        let canonical: String
        if let port = comps.port {
            guard port > 0 && port <= 65535 else { return nil }
            canonical = port == defaultPort ? "\(scheme)://\(host)" : "\(scheme)://\(host):\(port)"
        } else {
            canonical = "\(scheme)://\(host)"
        }
        guard raw.lowercased() == canonical else { return nil }
        return canonical
    }
}

/// Redacted credential payload returned only after OS user-presence verification.
/// `description` and `debugDescription` never expose `username` or `password`.
public struct StoredOriginCredential: Equatable, Sendable, CustomStringConvertible, CustomDebugStringConvertible {
    public let origin: String
    public let username: String
    public let password: String

    public init(origin: String, username: String, password: String) {
        self.origin = origin
        self.username = username
        self.password = password
    }

    public var description: String {
        "StoredOriginCredential(origin: \(origin), username: <redacted>, password: <redacted>)"
    }

    public var debugDescription: String { description }
}

/// Result of a one-shot macOS Keychain credential lookup. Never prints secret material.
public enum CredentialLookupResult: Equatable, Sendable, CustomStringConvertible, CustomDebugStringConvertible {
    case found(username: String, password: String)
    case notFound
    case userDenied
    case invalidOrigin
    case unavailable(String)

    public var description: String {
        switch self {
        case .found:
            return "CredentialLookupResult.found(username: <redacted>, password: <redacted>)"
        case .notFound:
            return "CredentialLookupResult.notFound"
        case .userDenied:
            return "CredentialLookupResult.userDenied"
        case .invalidOrigin:
            return "CredentialLookupResult.invalidOrigin"
        case .unavailable(let reason):
            return "CredentialLookupResult.unavailable(\(reason))"
        }
    }

    public var debugDescription: String { description }
}

public protocol CredentialBrokering: Sendable {
    func lookupCredential(origin: String) -> CredentialLookupResult
}

/// Outcome of reading one Keychain item scoped to a canonical origin service name.
public enum KeychainOriginReadOutcome: Equatable, Sendable {
    case found(StoredOriginCredential)
    case notFound
    case authFailed
    case osError(OSStatus)
}

private final class LockedFlag: @unchecked Sendable {
    private let lock = NSLock()
    private var _value = false

    var value: Bool {
        get { lock.withLock { _value } }
        set { lock.withLock { _value = newValue } }
    }
}

/// Hardware-backed macOS Keychain credential broker with mandatory OS user-presence verification
/// and strict exact-origin (`scheme` + `host` + optional non-default port) Keychain scoping.
public struct KeychainCredentialBroker: CredentialBrokering {
    public static let servicePrefix = "dev.vbcr.vani.ats-credential:"

    public typealias PresenceEvaluator = @Sendable (_ origin: String, _ reason: String) -> (allowed: Bool, context: AnyObject?)
    public typealias OriginItemReader = @Sendable (_ service: String, _ authContext: AnyObject?) -> KeychainOriginReadOutcome

    private let evaluatePresence: PresenceEvaluator
    private let readItem: OriginItemReader

    public init(
        evaluatePresence: @escaping PresenceEvaluator = KeychainCredentialBroker.defaultEvaluatePresence,
        readItem: @escaping OriginItemReader = KeychainCredentialBroker.defaultReadItem
    ) {
        self.evaluatePresence = evaluatePresence
        self.readItem = readItem
    }

    /// Strict Keychain service key scoped to exact canonical origin.
    public static func serviceName(forOrigin rawOrigin: String) -> String? {
        guard let canonical = CanonicalOrigin.parse(rawOrigin) else { return nil }
        return servicePrefix + canonical
    }

    /// Saves an ATS portal credential in the macOS Keychain with `.userPresence` access control,
    /// scoped strictly to the exact canonical origin. Never logs secret values.
    public static func saveCredential(origin rawOrigin: String, username: String, password: String) throws {
        guard let canonical = CanonicalOrigin.parse(rawOrigin),
              let service = serviceName(forOrigin: canonical) else {
            throw BankError("Origin must be an exact http(s) origin")
        }
        guard !username.isEmpty, username.utf8.count <= 512, !password.isEmpty, password.utf8.count <= 4096 else {
            throw BankError("Credential fields must be non-empty and bounded")
        }
        var acError: Unmanaged<CFError>?
        guard let accessControl = SecAccessControlCreateWithFlags(
            nil,
            kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            .userPresence,
            &acError
        ) else {
            throw BankError("Could not create Keychain user-presence access control")
        }
        let match: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
        ]
        SecItemDelete(match as CFDictionary)
        let add: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: username,
            kSecAttrDescription as String: canonical,
            kSecAttrLabel as String: "Vani ATS Sign-In (\(canonical))",
            kSecAttrAccessControl as String: accessControl,
            kSecValueData as String: Data(password.utf8),
        ]
        let status = SecItemAdd(add as CFDictionary, nil)
        guard status == errSecSuccess else {
            throw BankError("Keychain refused to save credential (status \(status))")
        }
    }

    public func lookupCredential(origin rawOrigin: String) -> CredentialLookupResult {
        guard let canonical = CanonicalOrigin.parse(rawOrigin),
              let service = Self.serviceName(forOrigin: canonical) else {
            return .invalidOrigin
        }
        let reason = "Release ATS sign-in credentials for \(canonical)"
        let presence = evaluatePresence(canonical, reason)
        guard presence.allowed else {
            return .userDenied
        }
        switch readItem(service, presence.context) {
        case .found(let item):
            // Fail closed if the returned Keychain record's origin does not match byte-for-byte.
            guard CanonicalOrigin.parse(item.origin) == canonical else {
                return .notFound
            }
            return .found(username: item.username, password: item.password)
        case .notFound:
            return .notFound
        case .authFailed:
            return .userDenied
        case .osError(let status):
            return .unavailable("Keychain lookup failed (status \(status))")
        }
    }

    public static func defaultEvaluatePresence(origin: String, reason: String) -> (allowed: Bool, context: AnyObject?) {
        let context = LAContext()
        var policyError: NSError?
        guard context.canEvaluatePolicy(.deviceOwnerAuthentication, error: &policyError) else {
            return (false, nil)
        }
        let sem = DispatchSemaphore(value: 0)
        let flag = LockedFlag()
        context.evaluatePolicy(.deviceOwnerAuthentication, localizedReason: reason) { success, _ in
            flag.value = success
            sem.signal()
        }
        let waited = sem.wait(timeout: .now() + .seconds(25))
        guard waited == .success, flag.value else {
            return (false, nil)
        }
        return (true, context)
    }

    public static func defaultReadItem(service: String, authContext: AnyObject?) -> KeychainOriginReadOutcome {
        var query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecReturnAttributes as String: true,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        if let ctx = authContext as? LAContext {
            query[kSecUseAuthenticationContext as String] = ctx
        }
        var out: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &out)
        switch status {
        case errSecSuccess:
            guard let dict = out as? [String: Any],
                  let storedService = dict[kSecAttrService as String] as? String,
                  storedService == service,
                  let storedOrigin = dict[kSecAttrDescription as String] as? String,
                  let username = dict[kSecAttrAccount as String] as? String,
                  let data = dict[kSecValueData as String] as? Data,
                  let password = String(data: data, encoding: .utf8) else {
                return .notFound
            }
            return .found(StoredOriginCredential(origin: storedOrigin, username: username, password: password))
        case errSecItemNotFound:
            return .notFound
        case errSecUserCanceled, errSecAuthFailed, errSecInteractionNotAllowed:
            return .authFailed
        default:
            return .osError(status)
        }
    }
}
