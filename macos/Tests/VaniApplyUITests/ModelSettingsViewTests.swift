import AppKit
import SwiftUI
import VaniApplyKit
import XCTest
@testable import VaniApply

/// Settings' model sections and their two sheets, laid out from a real `vani config models` reply
/// in a window that is never shown. Set VANI_SETTINGS_PNG_DIR to a folder to keep the images.
@MainActor
final class ModelSettingsViewTests: XCTestCase {
    private struct NoKeys: ModelKeyStore {
        func exists(service: String) -> Bool? { service == Keychain.openRouterService }
        func save(_ key: String, service: String) throws { XCTFail("a drawing saved a key") }
        func remove(service: String) throws { XCTFail("a drawing removed a key") }
    }

    private func vani() throws -> URL {
        let url = URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent().appendingPathComponent("build/vani")
        guard FileManager.default.isExecutableFile(atPath: url.path) else { throw XCTSkip("no Go vani at \(url.path); build it to draw its reply") }
        return url
    }

    private func world() throws -> (URL, String, String) {
        let bin = try vani()
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("model-settings-view-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let config = dir.appendingPathComponent("config.json").path, state = dir.appendingPathComponent("state").path
        let p = Process()
        p.executableURL = bin
        p.arguments = ["init"]
        p.environment = ["VANI_CONFIG": config, "VANI_STATE_DIR": state, "VANI_NO_KEYCHAIN": "1", "HOME": dir.path]
        p.standardOutput = FileHandle.nullDevice
        p.standardError = FileHandle.nullDevice
        try p.run()
        p.waitUntilExit()
        XCTAssertEqual(p.terminationStatus, 0)
        return (bin, config, state)
    }

    /// Lays the view out until `ready`, then draws it.
    private func draw<V: View>(_ name: String, _ view: V, size: NSSize, until ready: (NSView) -> Bool) async throws {
        let host = NSHostingView(rootView: view)
        let window = NSWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: [.borderless], backing: .buffered, defer: false)
        window.isReleasedWhenClosed = false
        window.contentView = host
        defer { window.contentView = nil; window.close() }
        let end = Date().addingTimeInterval(20)
        while !ready(host), Date() < end {
            host.layoutSubtreeIfNeeded()
            try await Task.sleep(for: .milliseconds(50))
        }
        XCTAssertTrue(ready(host), "\(name) never drew its content")
        host.layoutSubtreeIfNeeded()
        let rep = try XCTUnwrap(host.bitmapImageRepForCachingDisplay(in: host.bounds), name)
        host.cacheDisplay(in: host.bounds, to: rep)
        if let dir = ProcessInfo.processInfo.environment["VANI_SETTINGS_PNG_DIR"] {
            try FileManager.default.createDirectory(atPath: dir, withIntermediateDirectories: true)
            try XCTUnwrap(rep.representation(using: .png, properties: [:])).write(to: URL(fileURLWithPath: dir).appendingPathComponent("models-\(name).png"))
        }
    }

    private func fields(_ v: NSView) -> [String] {
        ((v as? NSTextField).map { [$0.stringValue] } ?? []) + v.subviews.flatMap(fields)
    }

    func testTheSectionsShowTheSavedModels() async throws {
        let (bin, config, state) = try world()
        let client = ModelSwitchClient(vaniBinary: bin, configPath: config, stateDir: state, timeout: 60)
        var provider = ProviderDraft()
        provider.name = "My Gateway"
        provider.baseURL = "https://gw.example.com/v1"
        provider.inputPrice = "1"
        provider.outputPrice = "2"
        _ = try client.saveProvider(provider.spec)
        _ = try client.save(ModelSelection(decisionModel: "google/gemini-decision-9", llmProvider: "anthropic", model: "claude-opus-99-1",
                                           triageModel: "claude-sonnet-5-5",
                                           workflows: [WorkflowSelection(workflow: "resume", provider: "my-gateway", model: "m-new")]))
        let view = Form {
            ModelSettingsSection(client: client, catalog: ModelCatalogClient(vaniBinary: bin, configPath: config, stateDir: state, launcher: nil, key: { _ in nil }),
                                 keys: NoKeys())
        }.formStyle(.grouped)
        try await draw("sections", view, size: NSSize(width: 640, height: 1750)) { host in
            let shown = self.fields(host)
            return shown.contains("google/gemini-decision-9") && shown.contains("claude-opus-99-1") && shown.contains("claude-sonnet-5-5")
        }
    }

    func testTheProviderSheetDraws() async throws {
        var draft = ProviderDraft()
        draft.name = "My Gateway"
        draft.baseURL = "https://gw.example.com/v1"
        let sheet = ProviderEditorSheet(draft, existing: []) { _, _ in nil }
        try await draw("provider", sheet, size: NSSize(width: 500, height: 580)) { self.fields($0).contains("https://gw.example.com/v1") }
    }

    func testTheCatalogSheetDrawsItsModels() async throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("catalog-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: dir) }
        let bin = dir.appendingPathComponent("vani")
        let reply = #"{"provider":"openrouter","models":[{"id":"a/alpha","label":"Alpha","input_nano_usd_per_token":4000,"output_nano_usd_per_token":20000},{"id":"b/beta"}],"truncated":false}"#
        try Data("#!/bin/sh\necho '\(reply)'\n".utf8).write(to: bin)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: bin.path)
        let provider = try JSONDecoder().decode(ModelChoices.LLMProvider.self, from: Data(#"{"id":"openrouter","label":"OpenRouter","type":"openai_compat"}"#.utf8))
        let sheet = ModelCatalogSheet(provider: provider, client: ModelCatalogClient(vaniBinary: bin, launcher: nil, key: { _ in nil })) { _ in }
        func hasTable(_ v: NSView) -> Bool { (v as? NSTableView).map { $0.numberOfRows == 2 } ?? v.subviews.contains(where: hasTable) }
        try await draw("catalog", sheet, size: NSSize(width: 520, height: 520), until: hasTable)
    }
}
