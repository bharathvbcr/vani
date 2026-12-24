import SwiftUI
import VaniApplyKit

/// Draft a long free-text answer with Claude (through `vani draft`), edit it, and
/// save it as a review-flagged answer.
struct DraftSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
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

    /// The Apply kit's copy of the sheet has its own demo ids.
    private let forJob: Bool

    /// Opens with the job's fields filled in (the Apply kit); no arguments opens it empty.
    init(company: String = "", title: String = "", posting: String = "", forJob: Bool = false) {
        self.forJob = forJob
        _company = State(initialValue: company)
        _title = State(initialValue: title)
        _posting = State(initialValue: posting)
    }

    var body: some View {
        AdaptiveSheetContainer(
            title: "Draft an answer",
            minWidth: 460,
            idealWidth: 620,
            minHeight: 360,
            idealHeight: 500
        ) {
            Form {
                TextField("Question", text: $question, prompt: Text("Why do you want to work here?"))
                TextField("Company", text: $company)
                TextField("Job title", text: $title)
                LabeledContent("Length") {
                    HStack(spacing: 8) {
                        TextField("Words", value: $words, format: .number)
                            .labelsHidden()
                            .multilineTextAlignment(.trailing)
                            .monospacedDigit()
                            .textFieldStyle(.roundedBorder)
                            .scaledNumericFieldWidth(72)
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
            Text("The configured language model sees the question, the posting and matching knowledge-base bullets. Never your name, contact details or work authorization.")
                .font(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            HStack {
                Button(running ? "Drafting…" : "Draft") { Task { await run() } }
                    .disabled(!canRun)
                if running { AccessibleSpinner("Drafting answer") }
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
                Button("Save as Answer", action: save)
                    .keyboardShortcut(.defaultAction)
                    .disabled(!canSave)
            }
        }
        .sheetErrorScope($errorMessage)
        .background {
            if DemoRegistry.current != nil { demoMarks }
        }
    }

    private var canRun: Bool { !running && !question.trimmingCharacters(in: .whitespaces).isEmpty }
    private var canSave: Bool { !draft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && model.storeError == nil }

    @ViewBuilder private var demoMarks: some View {
        if forJob {
            Color.clear
                .demoText("jobs.draft.question", $question)
                .demoNumber("jobs.draft.words", $words, in: 40...400)
                .demoText("jobs.draft.text", $draft)
                .demoAction("jobs.draft.run", enabled: canRun) { Task { await run() } }
        } else {
            Color.clear
                .demoText("answers.draft.question", $question)
                .demoText("answers.draft.company", $company)
                .demoText("answers.draft.title", $title)
                .demoNumber("answers.draft.words", $words, in: 40...400)
                .demoText("answers.draft.posting", $posting)
                .demoText("answers.draft.text", $draft)
                .demoAction("answers.draft.run", enabled: canRun) { Task { await run() } }
                .demoAction("answers.draft.save", enabled: canSave, save)
        }
    }

    private func save() {
        errorMessage = nil
        let q = question
        let text = draft
        Task { if await model.saveDraft(question: q, text: text) { dismiss() } }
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
            let draftStatus = "Drafted with \(reply.model ?? "the configured language model") from \(reply.evidence_items ?? 0) knowledge-base entries."
            status = draftStatus
            feedback?.announceStatus(draftStatus)
        } else {
            errorMessage = message(for: reply)
        }
    }

    private func message(for r: DraftReply) -> String {
        switch r.code {
        case "budget_exhausted": "Today's drafting budget is spent (decide.daily_usd.llm in Vani's config). Try again tomorrow."
        case "account": "anthropic-account could not start Vani with an Anthropic key: \(r.error ?? ""). Check the Anthropic account in Settings, or run `anthropic-account doctor`."
        case "config": "Vani is not set up for drafting: \(r.error ?? ""). Check Settings ▸ Vani (Jobs and drafting)."
        case "timeout": "The configured language model did not answer in time. Try again."
        case "ungrounded": r.ungroundedText ?? "Drafting failed."
        default: r.error ?? "Drafting failed."
        }
    }
}
