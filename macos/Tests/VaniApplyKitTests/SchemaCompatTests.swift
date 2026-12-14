import Foundation
import XCTest
@testable import VaniApplyKit

final class SchemaCompatTests: XCTestCase {
    func testBankValidatorPreservesUnknownFieldsAndVersion() throws {
        let nFixture = """
        {
          "version": 2,
          "futureTopLevel": {"channel": "beta"},
          "settings": {
            "captureSelfId": true,
            "disabledHosts": ["example.com"],
            "futureSettingFlag": 42
          },
          "answers": {
            "favorite_language": {
              "key": "favorite_language",
              "labels": ["Favorite language"],
              "kind": "text",
              "value": ["Swift"],
              "sensitivity": "standard",
              "signatures": ["sig1"],
              "uses": 3,
              "fills": 2,
              "updatedAt": "2026-10-20T00:00:00.000Z",
              "review": false,
              "futureAnswerMeta": "v2-tag"
            },
            "social_security_number": {
              "key": "social_security_number",
              "labels": ["SSN"],
              "kind": "text",
              "value": ["000-00-0000"],
              "sensitivity": "standard",
              "signatures": ["sig2"],
              "uses": 1,
              "fills": 0,
              "updatedAt": "2026-10-20T00:00:00.000Z",
              "review": false
            }
          }
        }
        """
        let res = try BankValidator.validate(json: Data(nFixture.utf8))
        XCTAssertEqual(res.bank.version, 2)
        // Security invariant: secret answers are still dropped even with unknown fields present.
        XCTAssertEqual(res.droppedSecret, 1)
        XCTAssertNil(res.bank.answers["social_security_number"])
        XCTAssertNotNil(res.bank.answers["favorite_language"])

        // Re-encode and verify all unknown fields survived.
        let encoded = try res.bank.encoded()
        let text = String(decoding: encoded, as: UTF8.self)
        XCTAssertTrue(text.contains("\"futureTopLevel\""))
        XCTAssertTrue(text.contains("\"futureSettingFlag\":42"))
        XCTAssertTrue(text.contains("\"futureAnswerMeta\":\"v2-tag\""))

        // Version 0 is still refused.
        let badVersion = nFixture.replacingOccurrences(of: "\"version\": 2", with: "\"version\": 0")
        XCTAssertThrowsError(try BankValidator.validate(json: Data(badVersion.utf8)))
    }

    func testDraftSettingsPreservesUnknownFields() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("draft-compat-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let nFixture = """
        {
          "vaniConfig": "/tmp/config.json",
          "vaniStateDir": "/tmp/state",
          "anthropicAccount": "work",
          "jobsHalfLifeDays": 14,
          "futureDraftOpt": {"enabled": true}
        }
        """
        try Data(nFixture.utf8).write(to: dir.appendingPathComponent("draft-settings.json"))
        let loaded = try DraftSettings.load(from: dir)
        XCTAssertEqual(loaded.vaniConfig, "/tmp/config.json")
        XCTAssertNotNil(loaded.extra["futureDraftOpt"])

        try loaded.save(to: dir)
        let resaved = try String(contentsOf: dir.appendingPathComponent("draft-settings.json"), encoding: .utf8)
        XCTAssertTrue(resaved.contains("\"futureDraftOpt\""))
    }

    func testNativeProtocolPingIncludesAppVersionAndCapabilities() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("proto-compat-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let store = BankStore(directory: dir)
        let reply = NativeProtocol.handle(["op": "ping"], store: store, source: .chrome)
        XCTAssertEqual(reply["ok"] as? Bool, true)
        XCTAssertEqual(reply["protocol"] as? Int, NativeProtocol.version)
        XCTAssertNotNil(reply["appVersion"] as? String)
        let caps = reply["capabilities"] as? [String] ?? []
        XCTAssertTrue(caps.contains("chunkedGet"))
        XCTAssertTrue(caps.contains("keychainBroker"))
    }

    func testCLISyncUpdatesSymlinkAndNeverClobbersRegularFile() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent("clisync-\(UUID().uuidString)")
        let bundle = root.appendingPathComponent("Vani Apply.app")
        let helper = bundle.appendingPathComponent("Contents/Helpers/vani")
        let binDir = root.appendingPathComponent("bin")
        try FileManager.default.createDirectory(at: helper.deletingLastPathComponent(), withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: binDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }

        try Data("#!/bin/sh\necho ok\n".utf8).write(to: helper)
        chmod(helper.path, 0o755)

        let link = binDir.appendingPathComponent("vani")
        let first = CLISync.sync(appBundle: bundle, linkLocations: [link])
        XCTAssertEqual(first, .updated(link: link, target: helper.resolvingSymlinksInPath().standardizedFileURL))

        let second = CLISync.sync(appBundle: bundle, linkLocations: [link])
        XCTAssertEqual(second, .upToDate(link))

        // Regular file is never overwritten.
        try FileManager.default.removeItem(at: link)
        try Data("standalone").write(to: link)
        let third = CLISync.sync(appBundle: bundle, linkLocations: [link])
        XCTAssertEqual(third, .skippedRegularFile(link))
    }

    func testKeychainBrokerRejectsUnlistedService() {
        let resp = KeychainBroker.execute(KeychainBrokerRequest(op: "get", service: "not-allowed", account: "user"))
        XCTAssertFalse(resp.ok)
        XCTAssertEqual(resp.code, "invalid")
    }
}
