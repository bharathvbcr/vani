import Foundation

/// Loads the packaged `NOTICE` and `LICENSE` files from the app bundle at runtime.
/// Never duplicates legal text in Swift source code; `macos/scripts/bundle.sh` stages both files
/// into `Contents/Resources/` via `scripts/compliance.sh`.
public struct LegalNoticesDocuments: Equatable, Sendable {
    public let notice: String
    public let license: String

    public init(notice: String, license: String) {
        self.notice = notice
        self.license = license
    }
}

public enum LegalNoticesError: Error, LocalizedError, Equatable, Sendable {
    case missingFile(String)
    case emptyFile(String)
    case unreadableFile(String, String)

    public var errorDescription: String? {
        switch self {
        case let .missingFile(name):
            return "Packaged \(name) file was not found in the application bundle."
        case let .emptyFile(name):
            return "Packaged \(name) file is empty."
        case let .unreadableFile(name, reason):
            return "Could not read packaged \(name): \(reason)"
        }
    }
}

public enum LegalNoticesLoader {
    public static let noticeFileName = "NOTICE"
    public static let licenseFileName = "LICENSE"

    /// Loads `NOTICE` and `LICENSE` from the given bundle's resources (defaults to `Bundle.main`).
    public static func load(from bundle: Bundle = .main) -> Result<LegalNoticesDocuments, LegalNoticesError> {
        let noticeResult = readFile(named: noticeFileName, url: bundle.url(forResource: noticeFileName, withExtension: nil))
        guard case let .success(notice) = noticeResult else {
            if case let .failure(err) = noticeResult { return .failure(err) }
            return .failure(.missingFile(noticeFileName))
        }
        let licenseResult = readFile(named: licenseFileName, url: bundle.url(forResource: licenseFileName, withExtension: nil))
        guard case let .success(license) = licenseResult else {
            if case let .failure(err) = licenseResult { return .failure(err) }
            return .failure(.missingFile(licenseFileName))
        }
        return .success(LegalNoticesDocuments(notice: notice, license: license))
    }

    /// Loads `NOTICE` and `LICENSE` from an explicit directory URL (used by unit tests).
    public static func load(fromDirectory directory: URL) -> Result<LegalNoticesDocuments, LegalNoticesError> {
        let noticeURL = directory.appendingPathComponent(noticeFileName)
        let licenseURL = directory.appendingPathComponent(licenseFileName)
        let noticeResult = readFile(named: noticeFileName, url: FileManager.default.fileExists(atPath: noticeURL.path) ? noticeURL : nil)
        guard case let .success(notice) = noticeResult else {
            if case let .failure(err) = noticeResult { return .failure(err) }
            return .failure(.missingFile(noticeFileName))
        }
        let licenseResult = readFile(named: licenseFileName, url: FileManager.default.fileExists(atPath: licenseURL.path) ? licenseURL : nil)
        guard case let .success(license) = licenseResult else {
            if case let .failure(err) = licenseResult { return .failure(err) }
            return .failure(.missingFile(licenseFileName))
        }
        return .success(LegalNoticesDocuments(notice: notice, license: license))
    }

    private static func readFile(named name: String, url: URL?) -> Result<String, LegalNoticesError> {
        guard let url else { return .failure(.missingFile(name)) }
        do {
            let text = try String(contentsOf: url, encoding: .utf8)
            guard !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
                return .failure(.emptyFile(name))
            }
            return .success(text)
        } catch {
            return .failure(.unreadableFile(name, error.localizedDescription))
        }
    }
}
