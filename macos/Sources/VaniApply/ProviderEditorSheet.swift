import SwiftUI
import VaniApplyKit

/// Adds or edits a provider: a name, an address and a key. Everything else follows from the
/// name and can be changed under Advanced.
struct ProviderEditorSheet: View {
    @Environment(\.dismiss) private var dismiss
    let existing: [String]
    /// Saves the provider and, when one was pasted, its key. Returns the problem to show.
    let save: (ProviderDraft, String) async -> UserFacingError?

    @State private var draft: ProviderDraft
    @State private var template = ProviderDraft.Template.custom
    @State private var key = ""
    @State private var busy = false
    @State private var problem: UserFacingError?
    @State private var advanced = false

    init(_ draft: ProviderDraft, existing: [String], save: @escaping (ProviderDraft, String) async -> UserFacingError?) {
        _draft = State(initialValue: draft)
        self.existing = existing
        self.save = save
    }

    var body: some View {
        let issue = draft.problem(existing: existing)
        AdaptiveSheetContainer(title: draft.editing == nil ? "Add provider" : "Edit provider",
                               minWidth: 440, idealWidth: 500, minHeight: 460, idealHeight: 560, scrollsBody: false) {
            Form {
                Section {
                    if draft.editing == nil {
                        Picker("Provider", selection: $template) {
                            ForEach(ProviderDraft.Template.allCases) { Text($0.title).tag($0) }
                        }
                        .onChange(of: template) { _, t in draft.apply(t) }
                        .demoChoice("settings.models.provider.template", $template)
                    }
                    TextField("Name", text: $draft.name, prompt: Text("My gateway"))
                        .demoText("settings.models.provider.name", $draft.name)
                    TextField("API address", text: $draft.baseURL, prompt: Text("https://api.example.com/v1"))
                        .autocorrectionDisabled()
                        .demoText("settings.models.provider.address", $draft.baseURL)
                    Toggle("Needs an API key", isOn: $draft.needsKey)
                        .demoToggle("settings.models.provider.needs_key", $draft.needsKey)
                    if draft.needsKey {
                        SecureField("API key", text: $key, prompt: Text(draft.editing == nil ? "Paste key" : "Paste to replace the saved key"))
                    }
                }
                Section {
                    TextField("Input price", text: $draft.inputPrice, prompt: Text("US$ per 1M tokens"))
                    TextField("Output price", text: $draft.outputPrice, prompt: Text("US$ per 1M tokens"))
                } footer: {
                    Text("Used for models whose own price is not known, so the daily cap can measure them. Not needed for a server on this Mac.")
                        .font(.caption).foregroundStyle(.secondary)
                }
                Section {
                    DisclosureGroup("Advanced", isExpanded: $advanced) {
                        Picker("API type", selection: $draft.api) {
                            ForEach(ProviderDraft.API.allCases) { Text($0.title).tag($0) }
                        }
                        .demoChoice("settings.models.provider.api", $draft.api)
                        if draft.editing == nil {
                            TextField("Provider ID", text: $draft.customID, prompt: Text(verbatim: draft.id))
                        }
                        if draft.needsKey {
                            TextField("Keychain item", text: $draft.customKeychainService, prompt: Text(verbatim: draft.keychainService))
                            TextField("Key variable", text: $draft.customKeyEnv, prompt: Text(verbatim: draft.keyEnv))
                        }
                    }
                    .demoToggle("settings.models.provider.advanced", $advanced)
                }
            }
            .formStyle(.grouped)
        } footer: {
            if let problem {
                InlineErrorBanner(error: problem, onDismiss: { self.problem = nil })
            }
            HStack {
                if let issue {
                    Text(issue).font(.caption).foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                }
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button(draft.editing == nil ? "Add Provider" : "Save Provider") {
                    Task { await submit() }
                }
                .keyboardShortcut(.defaultAction)
                .disabled(busy || issue != nil)
            }
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .interactiveDismissDisabled(busy)
    }

    private func submit() async {
        busy = true
        problem = await save(draft, key)
        busy = false
        if problem == nil { dismiss() }
    }
}
