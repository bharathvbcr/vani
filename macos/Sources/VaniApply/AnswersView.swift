import SwiftUI
import VaniApplyKit

struct AnswersView: View {
    @Environment(AppModel.self) private var model
    @State private var selection = Set<String>()
    @State private var search = ""
    @State private var editing: Answer?
    @State private var adding = false
    @State private var drafting = false
    @State private var deduping = false
    @State private var confirmDelete = false

    private var rows: [Answer] {
        let q = Classifier.normalizeLabel(search)
        guard !q.isEmpty else { return model.answers }
        return model.answers.filter { a in
            a.key.contains(q) || a.labels.contains { $0.contains(q) }
                || (a.sensitivity != .selfID && a.value.contains { $0.localizedCaseInsensitiveContains(search) })
        }
    }

    // The view is built in steps, each its own expression: as one chain it is near the compiler's
    // type-checking limit, and a slow CI host goes over it.
    var body: some View {
        list
        .toolbar {
            ToolbarItemGroup { toolbarItems }
        }
        // Asks about the first answer when none is selected, as the button would once one is.
        .demoSurface("answers.delete", item: Binding(get: { confirmDelete ? true : nil }, set: { confirmDelete = $0 != nil })) {
            if selection.isEmpty, let first = rows.first { selection = [first.id] }
            return selection.isEmpty ? nil : true
        }
        .confirmationDialog("Delete \(selection.count) answer\(selection.count == 1 ? "" : "s")?", isPresented: $confirmDelete) {
            Button("Delete", role: .destructive) {
                let keys = selection
                Task {
                    await model.delete(keys: keys)
                    selection.removeAll()
                }
            }
        } message: {
            Text("The next form will leave these questions blank until you answer them again.")
        }
        .sheet(item: $editing) { a in AnswerEditor(answer: a) }
        .demoSurface("answers.edit", item: $editing) { rows.first }
        .sheet(isPresented: $adding) { AddAnswerSheet() }
        .demoSurface("answers.add", isPresented: $adding)
        .sheet(isPresented: $drafting) { DraftSheet() }
        .demoSurface("answers.draft", isPresented: $drafting)
        .sheet(isPresented: $deduping) { DuplicatesSheet() }
        .demoSurface("answers.duplicates", isPresented: $deduping)
        .demoText("answers.search", $search)
        .navigationTitle("Answers")
    }

    @ViewBuilder private var toolbarItems: some View {
        Text("\(model.answers.count) answers · \(model.bankBytes / 1000) KB")
            .foregroundStyle(.secondary).font(.callout)
        Button { drafting = true } label: { Label("Draft an answer", systemImage: "sparkles") }
            .disabled(model.storeError != nil)
        Button { adding = true } label: { Label("Add Answer", systemImage: "plus") }
            .disabled(model.storeError != nil)
        Button { deduping = true } label: { Label("Find duplicates", systemImage: "rectangle.on.rectangle") }
            .disabled(model.storeError != nil || model.answers.count < 2)
        Button { confirmDelete = true } label: { Label("Delete", systemImage: "trash") }
            .disabled(selection.isEmpty || model.storeError != nil)
    }

    private var list: some View {
        table
        .contextMenu(forSelectionType: String.self) { keys in
            rowMenu(keys)
        } primaryAction: { keys in
            if let k = keys.first, let a = model.snapshot.bank.answers[k] { editing = a }
        }
        .searchable(text: $search, prompt: "Search questions and answers")
        .overlay {
            if model.answers.isEmpty && model.storeError == nil {
                ContentUnavailableView("No answers yet", systemImage: "text.bubble",
                                       description: Text("Submit an application with the browser extension, or add an answer here."))
            } else if rows.isEmpty && !search.isEmpty {
                ContentUnavailableView {
                    Label("No matching answers", systemImage: "magnifyingglass")
                } description: {
                    Text("No questions or answers match “\(search)”.")
                } actions: {
                    Button("Clear Search") { search = "" }
                }
            }
        }
    }

    @ViewBuilder private func rowMenu(_ keys: Set<String>) -> some View {
        if let a = answer(only: keys) {
            Button("Edit…") { editing = a }
        }
        // A right-click on empty space chooses no rows: nothing to delete.
        if !keys.isEmpty {
            Button("Delete", role: .destructive) { selection = keys; confirmDelete = true }
        }
    }

    /// The answer when exactly one row is chosen.
    private func answer(only keys: Set<String>) -> Answer? {
        guard keys.count == 1, let key = keys.first else { return nil }
        return model.snapshot.bank.answers[key]
    }

    private var table: some View {
        Table(rows, selection: $selection) {
            TableColumn("Question") { a in
                VStack(alignment: .leading, spacing: 2) {
                    Text(a.key)
                    if a.labels.count > 1 {
                        Text("\(a.labels.count) wordings").font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
            TableColumn("Answer") { a in
                HStack(spacing: 6) {
                    if a.sensitivity == .selfID {
                        Text("•••••• self-identification")
                            .foregroundStyle(.secondary)
                            .accessibilityLabel("Hidden self-identification answer")
                    } else {
                        Text(a.value.joined(separator: ", ")).lineLimit(2)
                    }
                    if a.review {
                        Text("draft").font(.caption2).padding(.horizontal, 4).background(.yellow.opacity(0.3), in: .capsule)
                    }
                }
            }
            TableColumn("Kind") { a in Text(a.kind.rawValue).foregroundStyle(.secondary) }
                .width(70)
            TableColumn("Saved") { a in Text("\(a.uses)") }.width(44)
            TableColumn("Filled") { a in Text("\(a.fills)") }.width(44)
            TableColumn("Updated") { a in Text(a.updatedAt.prefix(10)).foregroundStyle(.secondary) }.width(84)
        }
        .demoAnchor("answers.list")
    }
}

struct AnswerEditor: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    let answer: Answer
    @State private var text = ""
    @State private var revealed = false
    @State private var saveError: String?

    var body: some View {
        AdaptiveSheetContainer(
            title: answer.key,
            minWidth: 420,
            idealWidth: 500,
            minHeight: 300,
            idealHeight: 420
        ) {
            if answer.labels.count > 1 {
                DisclosureGroup("Seen as \(answer.labels.count) wordings") {
                    ForEach(answer.labels, id: \.self) { Text($0).foregroundStyle(.secondary) }
                }
            }
            if hidden {
                HStack {
                    Text("Self-identification answer hidden.").foregroundStyle(.secondary)
                    Button("Show") { revealed = true }
                }
            } else {
                Text(answer.kind.isChoice ? "One choice per line" : "Answer").font(.caption).foregroundStyle(.secondary)
                AccessibleTextEditor(answer.kind.isChoice ? "Choices, one per line" : "Answer", text: $text)
                    .font(.body)
                    .frame(minHeight: 120)
                    .border(.separator)
            }
            Text(caption)
                .font(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            if let message = saveError {
                InlineErrorBanner(message: message) { saveError = nil }
            }
        } footer: {
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save", action: save)
                    .keyboardShortcut(.defaultAction)
                    .disabled(hidden)
                    .demoAction("answers.edit.save", enabled: !hidden, save)
            }
        }
        .sheetErrorScope($saveError)
        .onAppear { text = Editing.text(of: answer) }
        // A hidden answer is not readable through a demo either.
        .background {
            if DemoRegistry.current != nil, !hidden { Color.clear.demoText("answers.edit.text", $text) }
        }
    }

    private var hidden: Bool { answer.sensitivity == .selfID && !revealed }

    private func save() {
        saveError = nil
        let key = answer.key
        let saving = text
        Task { if await model.edit(key: key, text: saving) { dismiss() } }
    }

    private var caption: String {
        var parts = ["Kind: \(answer.kind.rawValue)", "saved \(answer.uses)×", "filled \(answer.fills)×"]
        if !answer.signatures.isEmpty { parts.append("known on \(Set(answer.signatures.map { $0.split(separator: "|").first ?? "" }).count) sites") }
        parts.append("Over \(Limits.reviewChars) characters fills as a yellow draft.")
        return parts.joined(separator: " · ")
    }
}

struct AddAnswerSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var question = ""
    @State private var kind: FieldKind = .text
    @State private var text = ""
    @State private var saveError: String?

    private var sensitivity: Sensitivity {
        Classifier.classify(kind: kind, label: question, name: "", autocomplete: "")
    }

    /// A sibling wording's row that already holds this question (not the same key, which is "edit it").
    private var existing: Answer? {
        guard sensitivity != .secret, let a = Editing.owner(of: question, kind: kind, in: model.snapshot.bank),
              a.key != Classifier.normalizeLabel(question) else { return nil }
        return a
    }

    var body: some View {
        AdaptiveModalSheet(
            title: "Add an answer",
            minWidth: 440,
            idealWidth: 480,
            minHeight: 340,
            idealHeight: 440,
            dismissLabel: "Cancel",
            error: $saveError
        ) {
            Form {
                TextField("Question", text: $question, prompt: Text("as the form asks it, e.g. Notice period"))
                    .demoText("answers.add.question", $question)
                Picker("Kind", selection: $kind) {
                    ForEach(Editing.manualKinds, id: \.self) { Text($0.rawValue).tag($0) }
                }
                .demoChoice("answers.add.kind", $kind, options: Editing.manualKinds.map { ($0.rawValue, $0) })
            }
            Text(kind.isChoice ? "Choices to pick, one per line (matched to the form's options)" : "Answer")
                .font(.caption).foregroundStyle(.secondary)
            AccessibleTextEditor(kind.isChoice ? "Choices, one per line" : "Answer", text: $text)
                .frame(minHeight: 100)
                .border(.separator)
                .demoText("answers.add.text", $text)
            switch sensitivity {
            case .secret:
                Label(EditError.secret.description, systemImage: "lock.fill").foregroundStyle(.problem).font(.callout)
            case .selfID where !model.settings.captureSelfId:
                Label("Self-identification: saved, but filled only after you turn it on in Settings.", systemImage: "eye.slash")
                    .foregroundStyle(.secondary).font(.callout)
            default:
                Text("Matching uses the question's wording; the extension also learns other wordings when you submit.")
                    .foregroundStyle(.secondary).font(.caption)
            }
            if let existing {
                HStack {
                    Label("“\(existing.key)” already answers this question.", systemImage: "doc.on.doc")
                        .font(.callout).foregroundStyle(.warning)
                    Spacer()
                    Button("Add as a wording of “\(existing.key)”") {
                        saveError = nil
                        let label = question
                        let key = existing.key
                        Task { if await model.addWording(label, to: key) { dismiss() } }
                    }
                }
            }
        } primaryAction: {
            Button("Add", action: save)
                .keyboardShortcut(.defaultAction)
                .disabled(!canSave)
                .demoAction("answers.add.save", enabled: canSave, save)
        }
    }

    private var canSave: Bool { sensitivity != .secret && !question.trimmingCharacters(in: .whitespaces).isEmpty }

    private func save() {
        saveError = nil
        let q = question
        let k = kind
        let body = text
        Task { if await model.add(question: q, kind: k, text: body) { dismiss() } }
    }
}
