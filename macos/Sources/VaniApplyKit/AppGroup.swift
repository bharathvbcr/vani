import Foundation

public enum AppGroup {
    /// Default Apple Developer Team ID; overridden at build time via `VaniTeamID`
    /// in `Info.plist` (stamped by `macos/scripts/bundle.sh` from `VANI_TEAM_ID`)
    /// or at runtime via `VANI_TEAM_ID`.
    public static let defaultTeamID = "HAUHVD8M37"
    public static let groupSuffix = "dev.vbcr.vani"

    /// Resolves the active Apple Developer Team ID for this process.
    public static func resolveTeamID(
        bundle: Bundle = .main,
        environment: [String: String] = ProcessInfo.processInfo.environment
    ) -> String {
        if let fromPlist = DistributionChannel.infoValue(DistributionChannel.teamIDInfoPlistKey, bundle: bundle) {
            return fromPlist
        }
        if let fromEnv = environment["VANI_TEAM_ID"]?.trimmingCharacters(in: .whitespacesAndNewlines), !fromEnv.isEmpty {
            return fromEnv
        }
        return defaultTeamID
    }

    public static var teamID: String { resolveTeamID() }

    /// Team-ID-prefixed, so macOS 15+ grants the container without a provisioning profile
    /// on direct builds and App Sandbox shares it across the app, extension, and agents.
    public static var identifier: String { "\(teamID).\(groupSuffix)" }

    /// `<group container>/vani`, where sandboxed Mac App Store builds store
    /// Vani's default `config.json` and `state/` directory so the containing app,
    /// login agents, and embedded `vani` helper share one writable location.
    public static func vaniDirectory(for groupID: String = AppGroup.identifier) -> URL {
        if let base = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: groupID) {
            return base.appendingPathComponent("vani", isDirectory: true)
        }
        let home = FileManager.default.homeDirectoryForCurrentUser
        return home.appendingPathComponent("Library/Group Containers/\(groupID)/vani", isDirectory: true)
    }

    /// `<group container>/apply`, where the bank and the activity log live.
    /// Falls back to ~/Library/Group Containers/<identifier>/apply or Application Support
    /// when the binary is not signed with the App Group entitlement (e.g. dev/test builds).
    /// Can be overridden via the VANI_APPLY_STORE_DIR environment variable.
    public static func storeDirectory() throws -> URL {
        if let env = ProcessInfo.processInfo.environment["VANI_APPLY_STORE_DIR"], !env.isEmpty {
            return URL(fileURLWithPath: env, isDirectory: true)
        }
        if let base = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: identifier) {
            let apply = base.appendingPathComponent("apply", isDirectory: true)
            if isUsableDirectory(apply) || (try? FileManager.default.createDirectory(at: apply, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])) != nil {
                return apply
            }
        }
        let home = FileManager.default.homeDirectoryForCurrentUser
        let groupApply = home.appendingPathComponent("Library/Group Containers/\(identifier)/apply", isDirectory: true)
        if isUsableDirectory(groupApply) || (try? FileManager.default.createDirectory(at: groupApply, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])) != nil {
            return groupApply
        }
        if let appSupport = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first {
            let appSupportApply = appSupport.appendingPathComponent("Vani/apply", isDirectory: true)
            if isUsableDirectory(appSupportApply) || (try? FileManager.default.createDirectory(at: appSupportApply, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])) != nil {
                return appSupportApply
            }
        }
        throw BankError("App Group container \(identifier) is unavailable and no writable store directory could be resolved")
    }

    private static func isUsableDirectory(_ url: URL) -> Bool {
        let fm = FileManager.default
        var isDir: ObjCBool = false
        if fm.fileExists(atPath: url.path, isDirectory: &isDir) {
            return isDir.boolValue && fm.isWritableFile(atPath: url.path)
        }
        return false
    }
}
