import AppKit
import SwiftUI
import VaniApplyKit

struct BrowsersView: View {
    @Environment(AppModel.self) private var model
    @State private var idDraft = ""

    var body: some View {
        Form {
            Section("Safari") {
                LabeledContent("Extension") {
                    switch model.safariEnabled {
                    case .some(true): Label("On", systemImage: "checkmark.circle.fill").foregroundStyle(.green)
                    case .some(false): Label("Off", systemImage: "circle").foregroundStyle(.secondary)
                    case .none: Text(model.safariStateError ?? "Unknown").foregroundStyle(.secondary)
                    }
                }
                HStack {
                    Button("Open Safari Extension Settings") { model.openSafariSettings() }
                    Button("Refresh") { model.refreshSafari() }
                }
                Text("Turn on Vani Apply in Safari ▸ Settings ▸ Extensions and allow it on job sites. A development-signed build may also need Safari ▸ Settings ▸ Developer ▸ “Allow unsigned extensions”, which Safari resets when it quits.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Chrome") {
                ForEach(ChromeConnector.Browser.allCases, id: \.self) { b in
                    ChromeRow(browser: b, status: model.chromeStatus[b] ?? .notConnected)
                }
                Text("1. Install Vani Apply from the Chrome Web Store, then click Connect above. Connecting writes one file, \(ChromeConnector.hostName).json, in Chrome's NativeMessagingHosts folder; Disconnect removes it. Until then the extension keeps answers inside Chrome.")
                    .font(.caption).foregroundStyle(.secondary)
                LabeledContent("Extension ID") {
                    HStack {
                        TextField("Chrome Extension ID", text: $idDraft)
                            .labelsHidden()
                            .font(.body.monospaced())
                            .frame(minWidth: 160, maxWidth: 360)
                            .accessibilityLabel("Chrome Extension ID")
                        Button("Use") { model.extensionID = idDraft }
                            .disabled(!ChromeConnector.isValidExtensionID(idDraft) || idDraft == model.extensionID)
                        Button("Default") { idDraft = ChromeConnector.defaultExtensionID; model.extensionID = idDraft }
                            .disabled(model.extensionID == ChromeConnector.defaultExtensionID)
                    }
                }
                if model.extensionID != ChromeConnector.defaultExtensionID {
                    Toggle("Also allow local unpacked developer build", isOn: Binding(
                        get: { model.allowUnpackedChromeExtension },
                        set: { model.allowUnpackedChromeExtension = $0 }
                    ))
                }
                Text("For a Chrome Web Store install with a different ID or a local unpacked developer build: paste the 32-character ID from chrome://extensions above and click Use, then Reconnect. Turn on “Also allow local unpacked developer build” only if you also load dist-chrome unpacked (\(ChromeConnector.defaultExtensionID)). For local unpacked builds, turn on Developer mode in chrome://extensions, choose Load unpacked, and pick the folder below.")
                    .font(.caption).foregroundStyle(.secondary)
                HStack {
                    Button("Show Extension Folder") { NSWorkspace.shared.activateFileViewerSelecting([model.chromeExtensionFolder]) }
                        .disabled(!FileManager.default.fileExists(atPath: model.chromeExtensionFolder.path))
                    Button("Refresh") { model.refreshChrome() }
                }
            }
        }
        .formStyle(.grouped)
        .onAppear { idDraft = model.extensionID; model.refreshChrome(); model.refreshSafari() }
        .navigationTitle("Browsers")
    }
}

private struct ChromeRow: View {
    @Environment(AppModel.self) private var model
    let browser: ChromeConnector.Browser
    let status: ChromeConnector.Status

    var body: some View {
        LabeledContent(browser.rawValue) {
            HStack {
                switch status {
                case .browserNotFound:
                    Text("Not installed").foregroundStyle(.secondary)
                case .notConnected:
                    Text("Not connected").foregroundStyle(.secondary)
                    Button("Connect") { model.connect(browser) }
                case .connected:
                    Label("Connected", systemImage: "checkmark.circle.fill").foregroundStyle(.green)
                    Button("Disconnect") { model.disconnect(browser) }
                case let .stale(reason):
                    Label("Needs reconnecting: \(reason)", systemImage: "exclamationmark.triangle").foregroundStyle(.orange)
                    Button("Reconnect") { model.connect(browser) }
                    Button("Disconnect") { model.disconnect(browser) }
                }
            }
        }
    }
}
