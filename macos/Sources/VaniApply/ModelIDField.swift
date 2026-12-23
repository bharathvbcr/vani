import SwiftUI
import VaniApplyKit

/// A model id: typed, taken from the known ids in the menu, or picked from the provider's live
/// list. Any id is accepted, so a model released today needs no update of this app.
struct ModelIDField: View {
    let title: String
    @Binding var id: String
    var known: [ModelChoices.LLMModel] = []
    /// Opens the live list; nil when the provider publishes none.
    var browse: (() -> Void)?

    var body: some View {
        LabeledContent(title) {
            HStack(spacing: 6) {
                TextField(title, text: $id, prompt: Text("Model ID"))
                    .labelsHidden()
                    .textFieldStyle(.roundedBorder)
                    .autocorrectionDisabled()
                    .frame(minWidth: 180, maxWidth: 300)
                if !known.isEmpty {
                    Menu {
                        ForEach(known) { m in
                            Button(m.name) { id = m.id }
                        }
                    } label: {
                        Label("Known models for \(title)", systemImage: "chevron.up.chevron.down")
                            .labelStyle(.iconOnly)
                    }
                    .menuIndicator(.hidden)
                    .fixedSize()
                    .help("Known models")
                }
                if let browse {
                    Button("Browse\u{2026}", action: browse)
                        .help("Pick from the models this provider serves now")
                        .accessibilityLabel("Browse models for \(title)")
                }
            }
        }
    }
}
