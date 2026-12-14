import Foundation
import Darwin

/// Keeps the user's `vani` CLI symlink synchronized with the running
/// `Vani Apply.app/Contents/Helpers/vani` binary so Sparkle updates and
/// app relocations never leave the CLI out of sync with the Mac app.
public enum CLISync {
    public enum Outcome: Equatable, Sendable {
        case upToDate(URL)
        case updated(link: URL, target: URL)
        case skippedRegularFile(URL)
        case skippedMissingHelper(URL)
        case failed(String)
    }

    /// Default candidate symlink locations, tried in order (first writable wins).
    public static var defaultLinkLocations: [URL] {
        [
            URL(fileURLWithPath: "/usr/local/bin/vani"),
            URL(fileURLWithPath: NSHomeDirectory()).appendingPathComponent(".local/bin/vani"),
        ]
    }

    /// Synchronizes a `vani` symlink to `<appBundle>/Contents/Helpers/vani`.
    /// Never overwrites a regular (non-symlink) file so standalone developer builds
    /// installed manually are left untouched.
    @discardableResult
    public static func sync(appBundle: URL = Bundle.main.bundleURL,
                            linkLocations: [URL] = CLISync.defaultLinkLocations) -> Outcome {
        let helper = appBundle
            .resolvingSymlinksInPath()
            .standardizedFileURL
            .appendingPathComponent("Contents/Helpers/vani")
        guard FileManager.default.isExecutableFile(atPath: helper.path) else {
            return .skippedMissingHelper(helper)
        }

        var lastError = "no writable bin directory"
        var skippedRegular: URL?
        for link in linkLocations {
            let result = syncOne(link: link, target: helper)
            switch result {
            case .upToDate, .updated, .skippedMissingHelper:
                return result
            case .skippedRegularFile(let url):
                if skippedRegular == nil {
                    skippedRegular = url
                }
            case .failed(let reason):
                lastError = reason
            }
        }
        if let skippedRegular {
            return .skippedRegularFile(skippedRegular)
        }
        return .failed(lastError)
    }

    /// Synchronizes a single symlink path to `target`.
    public static func syncOne(link: URL, target: URL) -> Outcome {
        let fm = FileManager.default
        let dir = link.deletingLastPathComponent()
        var st = stat()
        if lstat(link.path, &st) == 0 {
            let mode = st.st_mode & S_IFMT
            guard mode == S_IFLNK else {
                return .skippedRegularFile(link)
            }
            if let existing = try? fm.destinationOfSymbolicLink(atPath: link.path),
               URL(fileURLWithPath: existing).standardizedFileURL.path == target.standardizedFileURL.path {
                return .upToDate(link)
            }
        } else {
            do {
                try fm.createDirectory(at: dir, withIntermediateDirectories: true)
            } catch {
                return .failed("cannot create \(dir.path): \(error.localizedDescription)")
            }
        }

        let tmp = dir.appendingPathComponent(".vani-cli-link.\(UUID().uuidString)")
        guard symlink(target.path, tmp.path) == 0 else {
            return .failed("symlink failed in \(dir.path): \(String(cString: strerror(errno)))")
        }
        if rename(tmp.path, link.path) != 0 {
            let err = String(cString: strerror(errno))
            unlink(tmp.path)
            return .failed("rename failed for \(link.path): \(err)")
        }
        return .updated(link: link, target: target)
    }
}
