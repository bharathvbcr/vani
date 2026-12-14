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

    /// Temporarily activates security-scoped access for every valid bookmark in
    /// `bookmarks` for the duration of `body`. Child processes signed with
    /// `com.apple.security.inherit` inherit active security-scoped grants while
    /// spawned inside `body`.
    public static func withAccess<T>(to bookmarks: [Data], _ body: () throws -> T) rethrows -> T {
        guard !bookmarks.isEmpty else { return try body() }
        var accessed: [URL] = []
        accessed.reserveCapacity(bookmarks.count)
        for data in bookmarks {
            if let resolved = try? resolve(data), resolved.url.startAccessingSecurityScopedResource() {
                accessed.append(resolved.url)
            }
        }
        defer {
            for url in accessed {
                url.stopAccessingSecurityScopedResource()
            }
        }
        return try body()
    }

    /// Holds active security-scoped resource grants for the lifetime of an app
    /// session or until replaced by updated settings.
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
