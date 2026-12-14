import Foundation
import XCTest
@testable import VaniApplyKit

final class SandboxDistributionTests: XCTestCase {
    func testDistributionChannelCompileTimeFlag() {
        #if MAC_APP_STORE
        XCTAssertEqual(DistributionChannel.current, .macAppStore)
        XCTAssertFalse(ChromeConnector.isSupported)
        #else
        XCTAssertEqual(DistributionChannel.current, .direct)
        XCTAssertTrue(ChromeConnector.isSupported)
        #endif
    }

    func testTeamIDParameterization() {
        // The test runner's bundle carries no VaniTeamID, and the environment is never consulted.
        XCTAssertEqual(AppGroup.resolveTeamID(), AppGroup.defaultTeamID)
        XCTAssertTrue(AppGroup.isValidTeamID("ABCDE12345"))
        XCTAssertFalse(AppGroup.isValidTeamID(""))
        XCTAssertFalse(AppGroup.isValidTeamID("ABC\" or 1"))
        XCTAssertFalse(AppGroup.isValidTeamID("ABCDE1234"))
        XCTAssertTrue(AgentConstants.machService.hasPrefix("\(AppGroup.identifier)."))
        XCTAssertTrue(AgentConstants.clientRequirement.contains(AgentConstants.teamID))
    }

    func testSandboxDetectionFromEnvironment() {
        XCTAssertFalse(DistributionChannel.isSandboxed(environment: [:]))
        XCTAssertFalse(DistributionChannel.isSandboxed(environment: ["APP_SANDBOX_CONTAINER_ID": ""]))
        XCTAssertTrue(DistributionChannel.isSandboxed(environment: ["APP_SANDBOX_CONTAINER_ID": "dev.vbcr.vani.apply"]))
    }

    func testVaniProcessMacAppStoreDefaultsUseAppGroupContainer() {
        let cfg = VaniProcess.defaultConfigPath(for: .macAppStore)
        let state = VaniProcess.defaultStateDir(for: .macAppStore)
        let vaniDir = AppGroup.vaniDirectory().path
        XCTAssertEqual(cfg, vaniDir + "/config.json")
        XCTAssertEqual(state, vaniDir + "/state")

        let directCfg = VaniProcess.defaultConfigPath(for: .direct)
        let directState = VaniProcess.defaultStateDir(for: .direct)
        XCTAssertEqual(directCfg, NSHomeDirectory() + "/Library/Application Support/Vani/config.json")
        XCTAssertEqual(directState, NSHomeDirectory() + "/Library/Application Support/Vani/state")

        let masEnv = VaniProcess.environment(configPath: nil, stateDir: nil, channel: .macAppStore)
        XCTAssertEqual(masEnv["VANI_CONFIG"], cfg)
        XCTAssertEqual(masEnv["VANI_STATE_DIR"], state)

        let directEnv = VaniProcess.environment(configPath: nil, stateDir: nil, channel: .direct)
        XCTAssertNil(directEnv["VANI_CONFIG"])
        XCTAssertNil(directEnv["VANI_STATE_DIR"])
    }

    func testChromeConnectorGatedInMacAppStore() throws {
        let support = try tempDir(self)
        try FileManager.default.createDirectory(at: support.appendingPathComponent("Google/Chrome"), withIntermediateDirectories: true)
        let connector = ChromeConnector(applicationSupport: support, hostBinary: URL(fileURLWithPath: "/bin/sh"), channel: .macAppStore)
        let id = ChromeConnector.defaultExtensionID

        XCTAssertFalse(ChromeConnector.isSupported(channel: .macAppStore))
        XCTAssertTrue(ChromeConnector.isSupported(channel: .direct))
        XCTAssertEqual(connector.status(.chrome, extensionID: id), .unsupportedInSandbox)
        XCTAssertEqual(connector.status(.chromium, extensionID: id), .unsupportedInSandbox)

        XCTAssertThrowsError(try connector.connect(.chrome, extensionID: id)) { error in
            XCTAssertTrue(String(describing: error).contains("Mac App Store"))
        }
        XCTAssertFalse(FileManager.default.fileExists(atPath: connector.manifestURL(.chrome).path),
                       "MAS build must not write Chrome NativeMessagingHosts manifest")
        XCTAssertNoThrow(try connector.disconnect(.chrome))
    }

    func testDraftSettingsBookmarkRoundTripAndClearing() throws {
        let dir = try tempDir(self)
        let fakeBookmark = Data("bookmark-bytes".utf8)
        let saved = DraftSettings(
            vaniConfig: "/tmp/custom/config.json",
            vaniStateDir: "/tmp/custom/state",
            vaniConfigBookmark: fakeBookmark,
            vaniStateDirBookmark: fakeBookmark
        )
        try saved.save(to: dir)
        let loaded = try DraftSettings.load(from: dir)
        XCTAssertEqual(loaded, saved)
        XCTAssertEqual(loaded.securityScopedBookmarks.count, 2)

        // Clearing paths clears stale bookmarks on validation.
        let cleared = try DraftSettings(
            vaniConfig: "",
            vaniStateDir: "",
            vaniConfigBookmark: fakeBookmark,
            vaniStateDirBookmark: fakeBookmark
        ).validated()
        XCTAssertNil(cleared.vaniConfigBookmark)
        XCTAssertNil(cleared.vaniStateDirBookmark)
        XCTAssertTrue(cleared.securityScopedBookmarks.isEmpty)
    }
}
