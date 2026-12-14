import Foundation

/// Creates, resolves, and activates macOS app-scoped security-scoped bookmarks
/// so sandboxed Mac App Store builds (and child `vani` processes inheriting the
/// sandbox) can access user-selected config and state paths across launches.
public enum SecurityScopedBookmarks {
    public struct Resolved: Sendable {
        public let url: URL
        public let isStale: Bool

        public init(url: URL, isStale: Bool) {
            self.url = url
            self.isStale = isStale
        }
    }

    /// Creates an app-scoped security-scoped bookmark for a user-selected file or folder.
    public static func create(for url: URL) throws -> Data {
        try url.bookmarkData(
            options: .withSecurityScope,
            includingResourceValuesForKeys: nil,
            relativeTo: nil
        )
    }

    /// Resolves a stored security-scoped bookmark back into a file URL.
    public static func resolve(_ data: Data) throws -> Resolved {
        var isStale = false
        let url = try URL(
            resolvingBookmarkData: data,
            options: .withSecurityScope,
            relativeTo: nil,
            bookmarkDataIsStale: &isStale
        )
        return Resolved(url: url, isStale: isStale)
    }

    /// Holds active security-scoped resource grants for the lifetime of an app
    /// session or until replaced by updated settings (AppModel.refreshDraftSettings).
    /// A `vani` child signed with `com.apple.security.inherit` (Helper-Inherit.entitlements)
    /// inherits the grants active when the app spawns it; the login agents, which launchd
    /// starts, hold none, so in a Mac App Store build they see only the App Group defaults.
    public final class ActiveScopes: @unchecked Sendable {
        private let lock = NSLock()
        private var urls: [URL] = []

        public init() {}

        deinit {
            stopAll()
        }

        /// Replaces any active scopes with the bookmarks in `bookmarks`, returning
        /// the URLs for which access was successfully started.
        @discardableResult
        public func replace(with bookmarks: [Data]) -> [URL] {
            var next: [URL] = []
            for data in bookmarks {
                if let resolved = try? SecurityScopedBookmarks.resolve(data),
                   resolved.url.startAccessingSecurityScopedResource() {
                    next.append(resolved.url)
                }
            }
            lock.lock()
            let previous = urls
            urls = next
            lock.unlock()
            for url in previous {
                url.stopAccessingSecurityScopedResource()
            }
            return next
        }

        public func stopAll() {
            lock.lock()
            let previous = urls
            urls = []
            lock.unlock()
            for url in previous {
                url.stopAccessingSecurityScopedResource()
            }
        }
    }
}
