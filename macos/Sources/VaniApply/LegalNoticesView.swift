import SwiftUI
import VaniApplyKit

/// Legal & Notices sheet that displays the packaged `NOTICE` and `LICENSE` files loaded at runtime.
struct LegalNoticesView: View {
    enum DocumentTab: String, CaseIterable, Identifiable {
        case notice = "NOTICE"
        case license = "LICENSE"
        var id: String { rawValue }
    }

    @Environment(\.dismiss) private var dismiss
    @State private var selectedTab: DocumentTab = .notice
    @State private var result: Result<LegalNoticesDocuments, LegalNoticesError> = LegalNoticesLoader.load()

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text("Legal & Notices")
                    .font(.title2.bold())
                Spacer()
                Button("Done") { dismiss() }
                    .keyboardShortcut(.cancelAction)
            }

            switch result {
            case let .success(docs):
                Picker("Document", selection: $selectedTab) {
                    ForEach(DocumentTab.allCases) { tab in
                        Text(tab.rawValue).tag(tab)
                    }
                }
                .pickerStyle(.segmented)
                .labelsHidden()
                .accessibilityLabel("Legal document")

                ScrollView {
                    Text(verbatim: selectedTab == .notice ? docs.notice : docs.license)
                        .font(.system(.callout, design: .monospaced))
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(12)
                }
                .background(Color(nsColor: .textBackgroundColor), in: RoundedRectangle(cornerRadius: 8))
                .overlay(
                    RoundedRectangle(cornerRadius: 8)
                        .stroke(Color.secondary.opacity(0.25), lineWidth: 1)
                )

            case let .failure(error):
                ContentUnavailableView {
                    Label("Legal notices unavailable", systemImage: "exclamationmark.triangle")
                } description: {
                    Text(error.localizedDescription)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .padding(20)
        .frame(minWidth: 580, idealWidth: 640, minHeight: 440, idealHeight: 520)
    }
}
