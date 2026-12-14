import Foundation
import XCTest
@testable import VaniApplyKit

final class LegalNoticesLoaderTests: XCTestCase {
    func testLoadsPackagedNoticeAndLicenseFromRepoRoot() throws {
        let repoRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
        let result = LegalNoticesLoader.load(fromDirectory: repoRoot)
        switch result {
        case let .success(docs):
            XCTAssertTrue(docs.notice.hasPrefix("Required Notice:"))
            XCTAssertTrue(docs.license.hasPrefix("Required Notice:"))
            XCTAssertTrue(docs.license.contains("PolyForm Noncommercial License 1.0.0"))
        case let .failure(error):
            XCTFail("Expected repo root LICENSE and NOTICE to load, got: \(error)")
        }
    }

    func testFailsExplicitlyWhenLicenseOrNoticeIsMissing() throws {
        let tmp = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: tmp, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tmp) }

        if case let .failure(err) = LegalNoticesLoader.load(fromDirectory: tmp) {
            XCTAssertEqual(err, .missingFile("NOTICE"))
        } else {
            XCTFail("Expected missingFile(NOTICE)")
        }

        try "Required Notice: test\n".write(to: tmp.appendingPathComponent("NOTICE"), atomically: true, encoding: .utf8)
        if case let .failure(err) = LegalNoticesLoader.load(fromDirectory: tmp) {
            XCTAssertEqual(err, .missingFile("LICENSE"))
        } else {
            XCTFail("Expected missingFile(LICENSE)")
        }
    }
}
