import Foundation

/// How this copy of Vani Apply is distributed.
///
/// - `.direct`: Developer ID or local development build. Unsandboxed; writes
///   Chrome's NativeMessagingHosts manifest and defaults Vani config/state to
///   `~/Library/Application Support/Vani`.
/// - `.macAppStore`: App Sandbox build for the Mac App Store. Defaults Vani
///   config/state to the shared App Group container, uses security-scoped
///   bookmarks for user-selected external paths, and gates Chrome native
///   messaging writes.
public enum DistributionChannel: String, Equatable, Sendable {
    case direct
    case macAppStore = "mas"

    public static let infoPlistKey = "VaniDistributionChannel"
    public static let teamIDInfoPlistKey = "VaniTeamID"

    /// The distribution channel of this build.
    public static var current: DistributionChannel {
        #if MAC_APP_STORE
        return .macAppStore
        #else
        return resolve()
        #endif
    }

    /// Resolves the distribution channel from the bundle's (or enclosing `.app`'s)
    /// `Info.plist`, defaulting to `.direct`.
    public static func resolve(bundle: Bundle = .main) -> DistributionChannel {
        if let raw = infoValue(infoPlistKey, bundle: bundle),
           let channel = DistributionChannel(rawValue: raw.lowercased()) {
            return channel
        }
        return .direct
    }

    /// True when the current process is actually executing inside macOS App Sandbox.
    public static func isSandboxed(environment: [String: String] = ProcessInfo.processInfo.environment) -> Bool {
        guard let id = environment["APP_SANDBOX_CONTAINER_ID"] else { return false }
        return !id.isEmpty
    }

    /// Reads a non-empty string value from `bundle`'s `Info.plist`, falling back to
    /// the enclosing `.app/Contents/Info.plist` for bare helper executables in
    /// `Contents/Helpers/` or `Contents/MacOS/`.
    public static func infoValue(_ key: String, bundle: Bundle = .main) -> String? {
        if let v = normalized(bundle.object(forInfoDictionaryKey: key) as? String) {
            return v
        }
        if let url = bundle.executableURL ?? Optional(bundle.bundleURL),
           let dict = enclosingAppInfoDictionary(for: url),
           let v = normalized(dict[key] as? String) {
            return v
        }
        return nil
    }

    private static func normalized(_ raw: String?) -> String? {
        guard let trimmed = raw?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    private static func enclosingAppInfoDictionary(for url: URL) -> [String: Any]? {
        var current = url.resolvingSymlinksInPath().standardizedFileURL
        for _ in 0..<8 {
            if current.pathExtension == "app" {
                let plist = current.appendingPathComponent("Contents/Info.plist")
                if let dict = NSDictionary(contentsOf: plist) as? [String: Any] {
                    return dict
                }
                return nil
            }
            let parent = current.deletingLastPathComponent()
            if parent.path == current.path { break }
            current = parent
        }
        return nil
    }
}
