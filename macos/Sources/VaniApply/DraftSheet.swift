import SwiftUI
import VaniApplyKit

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
    @State private var status: String?
    @State private var errorMessage: String?

    /// Opens with the job's fields filled in (the Apply kit); no arguments opens it empty.
    init(company: String = "", title: String = "", posting: String = "") {
        _company = State(initialValue: company)
        _title = State(initialValue: title)
        _posting = State(initialValue: posting)
    }

    var body: some View {
        AdaptiveSheetContainer(
            title: "Draft an answer with Claude",
            minWidth: 460,
            idealWidth: 620,
            minHeight: 360,
            idealHeight: 500
        ) {
            Form {
                TextField("Question", text: $question, prompt: Text("Why do you want to work here?"))
                TextField("Company", text: $company)
                TextField("Job title", text: $title)
                AdaptiveFormRow("Length", style: .form) {
                    HStack(spacing: 8) {
                        TextField("Words", value: $words, format: .number)
                            .labelsHidden()
                            .multilineTextAlignment(.trailing)
                            .monospacedDigit()
                            .textFieldStyle(.roundedBorder)
                            .scaledFrame(width: 72)
                            .accessibilityLabel("Maximum words")
                        Text("words")
                        Stepper("Length", value: $words, in: 40...400, step: 20)
                            .labelsHidden()
                            .fixedSize()
                            .accessibilityLabel("Maximum words")
                    }
                    .fixedSize(horizontal: true, vertical: false)
                }
                Text("How long the draft may be. From 40 to 400 words.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Text("Job posting (paste the description)").font(.caption).foregroundStyle(.secondary)
            AccessibleTextEditor("Job posting", text: $posting).frame(minHeight: 90).border(.separator)
            Text("Claude sees the question, the posting and matching knowledge-base bullets. Never your name, contact details or work authorization.")
                .font(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            HStack {
                Button(running ? "Drafting…" : "Draft") { Task { await run() } }
                    .disabled(running || question.trimmingCharacters(in: .whitespaces).isEmpty)
                if running { AccessibleStatusSpinner.decorative() }
                Spacer()
            }
            if let status {
                Text(status).font(.callout).foregroundStyle(.secondary).textSelection(.enabled)
            }
            if let message = errorMessage {
                InlineErrorBanner(message: message) { errorMessage = nil }
            }
            Text("Draft (edit before saving)").font(.caption).foregroundStyle(.secondary)
            AccessibleTextEditor("Draft", text: $draft).frame(minHeight: 150).border(.separator)
        } footer: {
            HStack {
                Text("Saved drafts fill yellow, for you to review on each form.")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Spacer()
                Button("Close", role: .cancel) { dismiss() }.keyboardShortcut(.cancelAction)
                Button("Save as Answer") {
                    errorMessage = nil
                    let q = question
                    let text = draft
                    Task { if await model.saveDraft(question: q, text: text) { dismiss() } }
                }
                    .keyboardShortcut(.defaultAction)
                    .disabled(draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty || model.storeError != nil)
            }
        }
        .sheetErrorScope($errorMessage)
        .liveStatusAnnouncement(draftStatusAnnouncement, isCompletion: !running)
    }

    private var draftStatusAnnouncement: String? {
        if running { return "Drafting answer…" }
        if let status { return status }
        if let errorMessage { return errorMessage }
        return nil
    }

    private func run() async {
        running = true
        status = nil
        errorMessage = nil
        defer { running = false }
        let job = DraftRequest.Job(company: company.isEmpty ? nil : company,
                                   title: title.isEmpty ? nil : title,
                                   description: posting.isEmpty ? nil : posting)
        let reply = await model.draft(DraftRequest(question: question, job: job, maxWords: words))
        if let text = reply.draft {
            draft = text
            status = "Drafted with \(reply.model ?? "Claude") from \(reply.evidence_items ?? 0) knowledge-base entries."
        } else {
            errorMessage = message(for: reply)
        }
    }

    private func message(for r: DraftReply) -> String {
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
