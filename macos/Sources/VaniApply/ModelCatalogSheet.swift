import SwiftUI
import VaniApplyKit

/// The models a provider serves now, searchable. Choosing one closes the sheet; nothing is
/// saved until Settings' own Save.
struct ModelCatalogSheet: View {
    @Environment(\.dismiss) private var dismiss
    let provider: ModelChoices.LLMProvider
    let client: ModelCatalogClient
    let choose: (ModelChoices.LLMModel) -> Void

    @State private var catalog: ModelCatalog?
    @State private var problem: UserFacingError?
    @State private var query = ""
    @State private var selected: String?
    @State private var attempt = 0

    var body: some View {
        let shown = catalog?.matching(query) ?? []
        AdaptiveSheetContainer(title: "\(provider.label) models", minWidth: 420, idealWidth: 520,
                               minHeight: 380, idealHeight: 520, scrollsBody: false) {
            VStack(alignment: .leading, spacing: 12) {
                if let problem {
                    InlineErrorBanner(error: problem, onRetry: { attempt += 1 }, onDismiss: { dismiss() })
                    Spacer()
                } else if let catalog {
                    TextField("Search models", text: $query)
                        .textFieldStyle(.roundedBorder)
                    List(shown, selection: $selected) { m in
                        VStack(alignment: .leading, spacing: 2) {
                            Text(verbatim: m.name)
                            Text(verbatim: detail(m)).font(.caption).foregroundStyle(.secondary)
                        }
                        .accessibilityElement(children: .combine)
                    }
                    .demoChoice("settings.models.catalog.model", $selected, options: shown.map { ($0.id, Optional($0.id)) })
                    .overlay {
                        if shown.isEmpty { ContentUnavailableView.search(text: query) }
                    }
                    Text(catalog.truncated
                         ? "Showing \(shown.count) of the first \(catalog.models.count) models. \(provider.label) lists more; type an ID that is not here."
                         : "Showing \(shown.count) of \(catalog.models.count) models.")
                        .font(.caption).foregroundStyle(.secondary)
                } else {
                    AccessibleSpinner("Loading \(provider.label)'s models")
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                }
            }
            .padding(20)
            // On the sheet, not the field: the field waits for the list, and the query is held either way.
            .demoText("settings.models.catalog.search", $query)
        } footer: {
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                    .keyboardShortcut(.cancelAction)
                Button("Use Model") { use(shown) }
                    .keyboardShortcut(.defaultAction)
                    .disabled(!shown.contains { $0.id == selected })
            }
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .task(id: attempt) { await load() }
    }

    private func detail(_ m: ModelChoices.LLMModel) -> String {
        [m.label.isEmpty ? nil : m.id, ModelPrice.summary(input: m.inputNanoUSD, output: m.outputNanoUSD)]
            .compactMap { $0 }.joined(separator: " \u{00B7} ")
    }

    private func use(_ shown: [ModelChoices.LLMModel]) {
        guard let m = shown.first(where: { $0.id == selected }) else { return }
        choose(m)
        dismiss()
    }

    private func load() async {
        problem = nil
        let client = client, provider = provider
        let result = await BlockingWork.run { try client.load(provider) }
        guard !Task.isCancelled else { return }
        switch result {
        case let .success(c): catalog = c
        case let .failure(err): problem = UserFacingErrorMapper.map(err)
        }
    }
}
