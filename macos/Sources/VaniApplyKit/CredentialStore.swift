import Foundation
import Security

/// Validated exact http(s) origin for Keychain credential scoping (scheme + host + optional non-default port).
public struct CredentialOrigin: Equatable, Hashable, Sendable {
    public static let maxBytes = 256

    public let scheme: String
    public let host: String
    public let port: Int
    public let canonical: String

    /// Parse and validate an exact canonical http(s) origin (matching WHATWG URL.origin).
    /// Refuses paths, queries, fragments, userinfo, non-http(s) schemes, and non-canonical forms.
    public static func parse(_ raw: String) -> CredentialOrigin? {
        guard !raw.isEmpty, raw.utf8.count <= maxBytes else { return nil }
        guard !raw.unicodeScalars.contains(where: { $0.value <= 0x20 || $0.value == 0x7F }) else { return nil }
        guard let comps = URLComponents(string: raw) else { return nil }
        guard let scheme = comps.scheme?.lowercased(), scheme == "http" || scheme == "https" else { return nil }
        guard let host = comps.host?.lowercased(), !host.isEmpty else { return nil }
        guard comps.user == nil, comps.password == nil, comps.path.isEmpty, comps.query == nil, comps.fragment == nil else {
            return nil
        }
        let defaultPort = scheme == "https" ? 443 : 80
        if let explicitPort = comps.port {
            guard explicitPort >= 1 && explicitPort <= 65535 else { return nil }
        }
        let effectivePort = comps.port ?? defaultPort
        let canonical = effectivePort == defaultPort
            ? "\(scheme)://\(host)"
            : "\(scheme)://\(host):\(effectivePort)"
        guard raw == canonical else { return nil }
        return CredentialOrigin(scheme: scheme, host: host, port: effectivePort, canonical: canonical)
    }
}

public struct StoredCredential: Equatable, Sendable {
    public let origin: String
    public let username: String
    public let password: String
    public let updatedAt: String

    public init(origin: String, username: String, password: String, updatedAt: String) {
        self.origin = origin
        self.username = username
        self.password = password
        self.updatedAt = updatedAt
    }
}

public struct CredentialSummary: Equatable, Sendable {
    public let origin: String
    public let username: String
    public let updatedAt: String

    public init(origin: String, username: String, updatedAt: String) {
        self.origin = origin
        self.username = username
        self.updatedAt = updatedAt
    }
}

public struct CredentialStoreError: Error, CustomStringConvertible, Sendable {
    public let code: String
    public let message: String

    public init(code: String, message: String) {
        self.code = code
        self.message = message
    }

    public var description: String { message }
}

public enum CredentialValidation {
    public static let maxUsernameBytes = 512
    public static let maxPasswordBytes = 4096

    public static func origin(_ raw: Any?) throws -> CredentialOrigin {
        guard let s = raw as? String, let parsed = CredentialOrigin.parse(s) else {
            throw CredentialStoreError(code: "bad_request", message: "credential op needs an exact http(s) origin")
        }
        return parsed
    }

    public static func username(_ raw: Any?) throws -> String {
        guard let s = raw as? String, !s.isEmpty, s.utf8.count <= maxUsernameBytes,
              !s.unicodeScalars.contains(where: { $0.value < 0x20 || $0.value == 0x7F }) else {
            throw CredentialStoreError(code: "bad_request", message: "credential username must be a non-empty string within \(maxUsernameBytes) bytes")
        }
        return s
    }

    public static func password(_ raw: Any?) throws -> String {
        guard let s = raw as? String, !s.isEmpty, s.utf8.count <= maxPasswordBytes else {
            throw CredentialStoreError(code: "bad_request", message: "credential password must be a non-empty string within \(maxPasswordBytes) bytes")
        }
        return s
    }
}

public protocol CredentialStoring: Sendable {
    func put(origin: String, username: String, password: String) throws -> StoredCredential
    func get(origin: String) throws -> StoredCredential?
    func listOrigins() throws -> [String]
    func listSummaries() throws -> [CredentialSummary]
    func delete(origin: String) throws -> Bool
}

/// macOS Keychain credential store backed by Security.framework `kSecClassInternetPassword` items.
/// Items are scoped by exact origin and `serviceIdentifier` (`kSecAttrSecurityDomain`), stored in the
/// Data Protection Keychain with `kSecAttrAccessGroup` so `vani-apply-host` (Chrome) and
/// `VaniApplyExtension` (Safari) share the same credentials without touching `bank.json`.
public struct KeychainCredentialStore: CredentialStoring, Sendable {
    public static let serviceIdentifier = "dev.vbcr.vani.credentials"

    public let serviceIdentifier: String
    public let accessGroup: String

    public init(serviceIdentifier: String = KeychainCredentialStore.serviceIdentifier,
                accessGroup: String = AppGroup.identifier) {
        self.serviceIdentifier = serviceIdentifier
        self.accessGroup = accessGroup
    }

    /// Base Keychain query matching a single exact-origin Vani internet-password item.
    internal func baseQuery(for origin: CredentialOrigin) -> [String: Any] {
        [
            kSecClass as String: kSecClassInternetPassword,
            kSecAttrServer as String: origin.host,
            kSecAttrProtocol as String: origin.scheme == "https" ? kSecAttrProtocolHTTPS : kSecAttrProtocolHTTP,
            kSecAttrPort as String: origin.port,
            kSecAttrPath as String: "",
            kSecAttrSecurityDomain as String: serviceIdentifier,
            kSecAttrAuthenticationType as String: kSecAttrAuthenticationTypeHTMLForm,
            kSecAttrAccessGroup as String: accessGroup,
            kSecUseDataProtectionKeychain as String: true,
            kSecAttrSynchronizable as String: false,
        ]
    }

    /// Full Keychain attribute dictionary for inserting a credential item.
    internal func putAttributes(for origin: CredentialOrigin, username: String, password: String) -> [String: Any] {
        var attrs = baseQuery(for: origin)
        attrs[kSecAttrAccount as String] = username
        attrs[kSecValueData as String] = Data(password.utf8)
        attrs[kSecAttrLabel as String] = "Vani (\(origin.canonical))"
        attrs[kSecAttrComment as String] = origin.canonical
        attrs[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        return attrs
    }

    /// Keychain query listing attributes (never secrets) for all Vani-scoped internet-password items.
    internal func listQuery() -> [String: Any] {
        [
            kSecClass as String: kSecClassInternetPassword,
            kSecAttrSecurityDomain as String: serviceIdentifier,
            kSecAttrAccessGroup as String: accessGroup,
            kSecUseDataProtectionKeychain as String: true,
            kSecAttrSynchronizable as String: false,
            kSecMatchLimit as String: kSecMatchLimitAll,
            kSecReturnAttributes as String: true,
            kSecReturnData as String: false,
        ]
    }

    public func put(origin: String, username: String, password: String) throws -> StoredCredential {
        let parsed = try CredentialValidation.origin(origin)
        let validUser = try CredentialValidation.username(username)
        let validPass = try CredentialValidation.password(password)

        try Self.refuseInDemo()
        let deleteStatus = SecItemDelete(baseQuery(for: parsed) as CFDictionary)
        if deleteStatus != errSecSuccess && deleteStatus != errSecItemNotFound {
            throw CredentialStoreError(code: "keychain", message: Self.errorMessage(action: "replace", status: deleteStatus))
        }
        let addStatus = SecItemAdd(putAttributes(for: parsed, username: validUser, password: validPass) as CFDictionary, nil)
        guard addStatus == errSecSuccess else {
            throw CredentialStoreError(code: "keychain", message: Self.errorMessage(action: "save", status: addStatus))
        }
        return StoredCredential(origin: parsed.canonical, username: validUser, password: validPass, updatedAt: Self.isoString(Date()))
    }

    public func get(origin: String) throws -> StoredCredential? {
        let parsed = try CredentialValidation.origin(origin)
        try Self.refuseInDemo()
        var query = baseQuery(for: parsed)
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        query[kSecReturnAttributes as String] = true
        query[kSecReturnData as String] = true

        var result: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &result)
        if status == errSecItemNotFound {
            return nil
        }
        guard status == errSecSuccess else {
            throw CredentialStoreError(code: "keychain", message: Self.errorMessage(action: "read", status: status))
        }
        guard let dict = result as? [String: Any],
              let username = dict[kSecAttrAccount as String] as? String,
              let data = dict[kSecValueData as String] as? Data,
              let password = String(data: data, encoding: .utf8) else {
            throw CredentialStoreError(code: "keychain", message: "Keychain returned a malformed credential item")
        }
        let updatedAt = (dict[kSecAttrModificationDate as String] as? Date).map(Self.isoString) ?? ""
        return StoredCredential(origin: parsed.canonical, username: username, password: password, updatedAt: updatedAt)
    }

    public func listOrigins() throws -> [String] {
        try listSummaries().map(\.origin)
    }

    /// A demo has no logins and asks the Keychain nothing.
    private static func refuseInDemo() throws {
        if DemoMode.root != nil { throw CredentialStoreError(code: "keychain", message: "a demo does not use the Keychain") }
    }

    public func listSummaries() throws -> [CredentialSummary] {
        try Self.refuseInDemo()
        var result: CFTypeRef?
        let status = SecItemCopyMatching(listQuery() as CFDictionary, &result)
        if status == errSecItemNotFound {
            return []
        }
        guard status == errSecSuccess else {
            throw CredentialStoreError(code: "keychain", message: Self.errorMessage(action: "list", status: status))
        }
        guard let rows = result as? [[String: Any]] else {
            return []
        }
        var byOrigin: [String: CredentialSummary] = [:]
        for row in rows {
            let parsedOrigin: CredentialOrigin?
            if let comment = row[kSecAttrComment as String] as? String,
               let parsed = CredentialOrigin.parse(comment) {
                parsedOrigin = parsed
            } else {
                parsedOrigin = Self.reconstructOrigin(from: row)
            }
            guard let origin = parsedOrigin?.canonical else { continue }
            let username = (row[kSecAttrAccount as String] as? String) ?? ""
            let updatedAt = (row[kSecAttrModificationDate as String] as? Date).map(Self.isoString) ?? ""
            byOrigin[origin] = CredentialSummary(origin: origin, username: username, updatedAt: updatedAt)
        }
        return byOrigin.values.sorted { $0.origin < $1.origin }
    }

    public func delete(origin: String) throws -> Bool {
        let parsed = try CredentialValidation.origin(origin)
        try Self.refuseInDemo()
        let status = SecItemDelete(baseQuery(for: parsed) as CFDictionary)
        if status == errSecItemNotFound {
            return false
        }
        guard status == errSecSuccess else {
            throw CredentialStoreError(code: "keychain", message: Self.errorMessage(action: "delete", status: status))
        }
        return true
    }

    private static func reconstructOrigin(from row: [String: Any]) -> CredentialOrigin? {
        guard let host = row[kSecAttrServer as String] as? String, !host.isEmpty else { return nil }
        let proto = row[kSecAttrProtocol as String] as? String
        let scheme: String
        if proto == (kSecAttrProtocolHTTPS as String) {
            scheme = "https"
        } else if proto == (kSecAttrProtocolHTTP as String) {
            scheme = "http"
        } else {
            return nil
        }
        let defaultPort = scheme == "https" ? 443 : 80
        let port = (row[kSecAttrPort as String] as? Int) ?? defaultPort
        let candidate = port == defaultPort ? "\(scheme)://\(host.lowercased())" : "\(scheme)://\(host.lowercased()):\(port)"
        return CredentialOrigin.parse(candidate)
    }

    private static func isoString(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter.string(from: date)
    }

    static func errorMessage(action: String, status: OSStatus) -> String {
        if status == errSecMissingEntitlement {
            return "this build of Vani Apply cannot \(action) sign-ins: it is not signed for the shared Keychain, which needs an Apple provisioning profile"
        }
        if let cfMsg = SecCopyErrorMessageString(status, nil) as String? {
            return "Keychain could not \(action) credential (\(status): \(cfMsg))"
        }
        return "Keychain could not \(action) credential (OSStatus \(status))"
    }
}

/// Thread-safe in-memory credential store for unsigned SwiftPM unit tests.
public final class InMemoryCredentialStore: CredentialStoring, @unchecked Sendable {
    private let lock = NSLock()
    private var items: [String: StoredCredential] = [:]

    public init() {}

    public func put(origin: String, username: String, password: String) throws -> StoredCredential {
        let parsed = try CredentialValidation.origin(origin)
        let validUser = try CredentialValidation.username(username)
        let validPass = try CredentialValidation.password(password)
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let record = StoredCredential(
            origin: parsed.canonical,
            username: validUser,
            password: validPass,
            updatedAt: formatter.string(from: Date())
        )
        lock.withLock { items[parsed.canonical] = record }
        return record
    }

    public func get(origin: String) throws -> StoredCredential? {
        let parsed = try CredentialValidation.origin(origin)
        return lock.withLock { items[parsed.canonical] }
    }

    public func listOrigins() throws -> [String] {
        lock.withLock { items.keys.sorted() }
    }

    public func listSummaries() throws -> [CredentialSummary] {
        lock.withLock {
            items.values
                .map { CredentialSummary(origin: $0.origin, username: $0.username, updatedAt: $0.updatedAt) }
                .sorted { $0.origin < $1.origin }
        }
    }

    public func delete(origin: String) throws -> Bool {
        let parsed = try CredentialValidation.origin(origin)
        return lock.withLock { items.removeValue(forKey: parsed.canonical) != nil }
    }
}
