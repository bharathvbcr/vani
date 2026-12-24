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
                    case .some(true): Label("On", systemImage: "checkmark.circle.fill").foregroundStyle(.healthy)
                    case .some(false): Label("Off", systemImage: "circle").foregroundStyle(.secondary)
                    case .none: Text(model.safariStateError ?? "Unknown").foregroundStyle(.secondary)
                    }
                }
                .demoAnchor("browsers.safari")
                HStack {
                    Button("Open Safari Extension Settings") { model.openSafariSettings() }
                    Button("Refresh") { model.refreshSafari() }
                }
                Text("Turn on Vani Apply in Safari ▸ Settings ▸ Extensions and allow it on job sites. A development-signed build may also need Safari ▸ Settings ▸ Developer ▸ “Allow unsigned extensions”, which Safari resets when it quits.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Chrome") {
                if ChromeConnector.isSupported {
                    ForEach(ChromeConnector.Browser.allCases, id: \.self) { b in
                        ChromeRow(browser: b, status: model.chromeStatus[b] ?? .notConnected)
                            .demoAnchor(b == .chrome ? "browsers.chrome" : "")
                    }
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
                        Toggle("Also allow the local unpacked build (\(ChromeConnector.defaultExtensionID))", isOn: Binding(
                            get: { model.allowUnpackedChromeExtension },
                            set: { model.allowUnpackedChromeExtension = $0 }
                        ))
                        .demoAnchor("browsers.chrome.allow_unpacked")
                    }
                    Text("1. In chrome://extensions turn on Developer mode, choose Load unpacked and pick the extension folder. 2. Check that the ID Chrome shows matches the one above. 3. Click Connect. Connecting writes one file, \(ChromeConnector.hostName).json, in Chrome's NativeMessagingHosts folder; Disconnect removes it. Until then the extension keeps answers inside Chrome. With a different ID above (a copy installed another way), the toggle also lets the unpacked build connect; reconnect after changing it.")
                        .font(.caption).foregroundStyle(.secondary)
                    HStack {
                        Button("Show Extension Folder") { External.reveal([model.chromeExtensionFolder]) }
                            .disabled(!FileManager.default.fileExists(atPath: model.chromeExtensionFolder.path))
                        Button("Refresh") { model.refreshChrome() }
                    }
                } else {
                    LabeledContent("Status") {
                        Label("Direct-download release required", systemImage: "lock.shield")
                            .foregroundStyle(.secondary)
                    }
                    Text("The Mac App Store edition runs inside macOS App Sandbox and cannot write Chrome's NativeMessagingHosts manifest. Use Safari here, or install the notarized direct-download release from GitHub (bharathvbcr/vani) for Chrome native messaging and standalone CLI workflows.")
                        .font(.caption).foregroundStyle(.secondary)
                }
            }
        }
        .formStyle(.grouped)
        .onAppear { idDraft = model.extensionID; model.refreshChrome(); model.refreshSafari() }
        .onChange(of: model.extensionID) { idDraft = model.extensionID }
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
                    Label("Connected", systemImage: "checkmark.circle.fill").foregroundStyle(.healthy)
                    Button("Disconnect") { model.disconnect(browser) }
                case let .stale(reason):
                    Label("Needs reconnecting: \(reason)", systemImage: "exclamationmark.triangle").foregroundStyle(.warning)
                    Button("Reconnect") { model.connect(browser) }
                    Button("Disconnect") { model.disconnect(browser) }
                case .unsupportedInSandbox:
                    Text("Unavailable in Mac App Store build").foregroundStyle(.secondary)
                }
            }
        }
    }
}
