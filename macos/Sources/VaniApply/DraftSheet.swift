import SwiftUI
import VaniApplyKit

enum DraftStatus: Equatable, Sendable {
    case success(String)
    case error(String)

    static func classify(_ reply: DraftReply) -> DraftStatus {
        if reply.draft != nil {
            return .success("Drafted with \(reply.model ?? "Claude") from \(reply.evidence_items ?? 0) knowledge-base entries.")
        }
        return .error(errorMessage(for: reply))
    }

    static func errorMessage(for r: DraftReply) -> String {
        switch r.code {
        case "budget_exhausted": "Today's Claude budget is spent (decide.daily_usd.llm in Vani's config). Try again tomorrow."
        case "account": "anthropic-account could not start Vani with an Anthropic key: \(r.error ?? ""). Check the Anthropic account in Settings, or run `anthropic-account doctor`."
        case "config": "Vani is not set up for drafting: \(r.error ?? ""). Check Settings ▸ Claude drafting."
        case "timeout": "Claude did not answer in time. Try again."
        case "ungrounded": r.ungroundedText ?? "Drafting failed."
        default: r.error ?? "Drafting failed."
        }
    }
}

/// Draft a long free-text answer with Claude (through `vani draft`), edit it, and
/// save it as a review-flagged answer.
struct DraftSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var question = ""
    @State private var company = ""
    @State private var title = ""
    @State private var posting = ""
    @State private var words = 180
    @State private var draft = ""
    @State private var running = false
    @State private var status: DraftStatus?
    @State private var saveError: String?

    /// Opens with the job's fields filled in (the Apply kit); no arguments opens it empty.
    init(company: String = "", title: String = "", posting: String = "") {
        _company = State(initialValue: company)
        _title = State(initialValue: title)
        _posting = State(initialValue: posting)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("Draft an answer with Claude").font(.headline)
            Form {
                TextField("Question", text: $question, prompt: Text("Why do you want to work here?"))
                    .onChange(of: question) { saveError = nil }
                TextField("Company", text: $company)
                TextField("Job title", text: $title)
                LabeledContent("Length") {
                    HStack(spacing: 8) {
                        TextField("Words", value: $words, format: .number)
                            .labelsHidden()
                            .multilineTextAlignment(.trailing)
                            .monospacedDigit()
                            .textFieldStyle(.roundedBorder)
                            .frame(width: 72)
                            .accessibilityLabel("Maximum words")
                        Text("words")
                        Stepper("Length", value: $words, in: 40...400, step: 20)
                            .labelsHidden()
                            .fixedSize()
                    }
                    .fixedSize(horizontal: true, vertical: false)
                }
                Text("How long the draft may be. From 40 to 400 words.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Text("Job posting (paste the description)").font(.caption).foregroundStyle(.secondary)
            TextEditor(text: $posting).frame(minHeight: 90).border(.separator)
            Text("Claude sees the question, the posting and matching knowledge-base bullets. Never your name, contact details or work authorization.")
                .font(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            HStack {
                Button(running ? "Drafting…" : "Draft") { Task { await run() } }
                    .disabled(running || question.trimmingCharacters(in: .whitespaces).isEmpty)
                if running { ProgressView().controlSize(.small) }
                Spacer()
            }
            if let status {
                switch status {
                case let .success(message):
                    Text(message).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
                case let .error(message):
                    SheetErrorBanner(message: message)
                }
            }
            Text("Draft (edit before saving)").font(.caption).foregroundStyle(.secondary)
            TextEditor(text: $draft)
                .frame(minHeight: 150)
                .border(.separator)
                .onChange(of: draft) { saveError = nil }
            if let saveError {
                SheetErrorBanner(message: saveError)
            }
            HStack {
                Text("Saved drafts fill yellow, for you to review on each form.").font(.caption).foregroundStyle(.secondary)
                Spacer()
                Button("Close", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save as Answer") {
                    saveError = nil
                    let q = question
                    let text = draft
                    Task {
                        switch await model.saveDraft(question: q, text: text, reportError: false) {
                        case .success: dismiss()
                        case let .failure(error): saveError = error.description
                        }
                    }
                }
                    .keyboardShortcut(.defaultAction)
                    .disabled(draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || model.storeError != nil)
            }
        }
        .padding(20)
        .frame(width: 620)
    }

    private func run() async {
        running = true
        status = nil
        saveError = nil
        defer { running = false }
        let job = DraftRequest.Job(company: company.isEmpty ? nil : company,
                                   title: title.isEmpty ? nil : title,
                                   description: posting.isEmpty ? nil : posting)
        let reply = await model.draft(DraftRequest(question: question, job: job, maxWords: words))
        if let text = reply.draft {
            draft = text
        }
        status = DraftStatus.classify(reply)
    }
}
