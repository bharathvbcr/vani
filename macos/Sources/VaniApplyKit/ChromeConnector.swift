import Foundation

// Registers the native messaging host with Chrome (and Chromium) for this
// user: a small JSON manifest naming the host binary and the extension id(s)
// allowed to start it. Only an explicit "Connect" in the app writes it;
// "Disconnect" removes exactly that file.

public struct ChromeConnector {
    public static let hostName = "dev.vbcr.vani_apply"
    /// The id Chrome derives from the public key in extension/static/chrome-key.json (local unpacked build).
    public static let defaultExtensionID = "clhaobdmkmapebgnmpcfmakbfakmgfip"
    /// The Chrome Web Store-assigned extension id once published (nil until a store listing is live).
    public static let storeExtensionID: String? = nil

    public enum Browser: String, CaseIterable, Sendable {
        case chrome = "Google Chrome"
        case chromium = "Chromium"

        /// Relative to ~/Library/Application Support.
        var hostsDirectory: String {
            switch self {
            case .chrome: "Google/Chrome/NativeMessagingHosts"
            case .chromium: "Chromium/NativeMessagingHosts"
            }
        }
        /// The browser's profile root; its presence means the browser has been run.
        var profileDirectory: String {
            switch self {
            case .chrome: "Google/Chrome"
            case .chromium: "Chromium"
            }
        }
    }

    public enum Status: Equatable, Sendable {
        case browserNotFound
        case notConnected
        case connected
        /// A manifest exists but names another binary or extension (the app moved, or the id changed).
        case stale(reason: String)
        /// Mac App Store sandboxed build: writing to Chrome's NativeMessagingHosts folder is unsupported.
        case unsupportedInSandbox
    }

    /// True when this build can write Chrome's NativeMessagingHosts manifest.
    /// Sandboxed Mac App Store builds cannot write outside their container without user grants.
    public static func isSupported(channel: DistributionChannel = .current) -> Bool {
        channel != .macAppStore
    }

    public static var isSupported: Bool { isSupported(channel: .current) }

    public let applicationSupport: URL
    public let hostBinary: URL
    public let channel: DistributionChannel

    public init(applicationSupport: URL, hostBinary: URL, channel: DistributionChannel = .direct) {
        self.applicationSupport = applicationSupport
        self.hostBinary = hostBinary
        self.channel = channel
    }

    public static func forCurrentUser(hostBinary: URL, channel: DistributionChannel = .current,
                                      demo: DemoRoot? = DemoMode.root) -> ChromeConnector {
        let home = demo?.home ?? FileManager.default.homeDirectoryForCurrentUser
        return ChromeConnector(
            applicationSupport: home.appendingPathComponent("Library/Application Support"),
            hostBinary: hostBinary,
            channel: channel
        )
    }

    public func manifestURL(_ browser: Browser) -> URL {
        applicationSupport.appendingPathComponent(browser.hostsDirectory).appendingPathComponent("\(Self.hostName).json")
    }

    public static func isValidExtensionID(_ id: String) -> Bool {
        id.count == 32 && id.unicodeScalars.allSatisfy { $0.value >= 97 && $0.value <= 112 } // a...p
    }

    /// Combines the primary/custom extension id, the published Chrome Web Store id (if configured),
    /// and the unpacked developer id (`defaultExtensionID`), deduplicated in order.
    public static func resolvedExtensionIDs(primary: String? = nil, includeDefault: Bool = true) -> [String] {
        var out: [String] = []
        for candidate in [primary, storeExtensionID, includeDefault ? defaultExtensionID : nil] {
            guard let id = candidate, !id.isEmpty, !out.contains(id) else { continue }
            out.append(id)
        }
        return out
    }

    /// Validates every extension id with `isValidExtensionID` and returns deduplicated `chrome-extension://<id>/` origins.
    public static func allowedOrigins(for extensionIDs: [String]) throws -> [String] {
        guard !extensionIDs.isEmpty else {
            throw BankError("at least one Chrome extension id is required")
        }
        var seen = Set<String>()
        var origins: [String] = []
        for id in extensionIDs {
            guard Self.isValidExtensionID(id) else {
                throw BankError("\(id) is not a Chrome extension id")
            }
            if seen.insert(id).inserted {
                origins.append("chrome-extension://\(id)/")
            }
        }
        return origins
    }

    public func manifest(extensionID: String) throws -> Data {
        try manifest(extensionIDs: [extensionID])
    }

    public func manifest(extensionIDs: [String]) throws -> Data {
        let origins = try Self.allowedOrigins(for: extensionIDs)
        let obj: [String: Any] = [
            "name": Self.hostName,
            "description": "Vani Apply answer bank",
            "path": hostBinary.path,
            "type": "stdio",
            "allowed_origins": origins,
        ]
        return try JSONSerialization.data(withJSONObject: obj, options: [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes])
    }

    public func status(_ browser: Browser, extensionID: String) -> Status {
        status(browser, extensionIDs: [extensionID])
    }

    public func status(_ browser: Browser, extensionIDs: [String]) -> Status {
        guard Self.isSupported(channel: channel) else { return .unsupportedInSandbox }
        let fm = FileManager.default
        let url = manifestURL(browser)
        guard let data = fm.contents(atPath: url.path) else {
            let profile = applicationSupport.appendingPathComponent(browser.profileDirectory)
            return fm.fileExists(atPath: profile.path) ? .notConnected : .browserNotFound
        }
        guard let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else {
            return .stale(reason: "the host manifest is unreadable")
        }
        if obj["path"] as? String != hostBinary.path { return .stale(reason: "it points at another copy of the app") }
        guard let expectedOrigins = try? Self.allowedOrigins(for: extensionIDs) else {
            return .stale(reason: "the configured extension id is invalid")
        }
        if obj["allowed_origins"] as? [String] != expectedOrigins {
            return .stale(reason: "it allows a different extension id")
        }
        if !fm.isExecutableFile(atPath: hostBinary.path) { return .stale(reason: "the host binary is missing") }
        return .connected
    }

    public func connect(_ browser: Browser, extensionID: String) throws {
        try connect(browser, extensionIDs: [extensionID])
    }

    public func connect(_ browser: Browser, extensionIDs: [String]) throws {
        guard Self.isSupported(channel: channel) else {
            throw BankError("Chrome native messaging is not available in the Mac App Store version of Vani Apply. Download the notarized direct release from GitHub to connect Chrome.")
        }
        let data = try manifest(extensionIDs: extensionIDs)
        let url = manifestURL(browser)
        try FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try data.write(to: url, options: .atomic)
    }

    /// Remove our manifest only; never anything else in that directory.
    public func disconnect(_ browser: Browser) throws {
        guard Self.isSupported(channel: channel) else { return }
        let url = manifestURL(browser)
        if FileManager.default.fileExists(atPath: url.path) { try FileManager.default.removeItem(at: url) }
    }
}
