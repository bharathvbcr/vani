import SwiftUI
import VaniApplyKit

/// The weekly Audit: one posting at a time, "would you apply?", using
/// Command-modified shortcuts by default (⌘Y, ⌘M, ⌘N, ⌘S) or optional
/// single-key shortcuts when enabled in Draw options. Vani's own readings are
/// hidden so they cannot sway the answer; the answers are the labels
/// `vani relevance` measures the ranking against.
struct AuditView: View {
    static let singleKeyShortcutsKey = "audit.singleKeyShortcuts"

    @Environment(AuditModel.self) private var model
    @State private var showDrawOptions = false
    @AppStorage(AuditView.singleKeyShortcutsKey) private var singleKeyShortcuts = false

    static func shortcutModifiers(singleKey: Bool) -> EventModifiers {
        singleKey ? [] : .command
    }

    static func verdictShortcutLabel(for verdict: AuditVerdict, singleKey: Bool) -> String {
        let key = String(verdict.shortcut).uppercased()
        return singleKey ? "\(verdict.title)  \(key)" : "\(verdict.title)  ⌘\(key)"
    }

    static func verdictShortcutHint(for verdict: AuditVerdict, singleKey: Bool) -> String {
        let key = String(verdict.shortcut).uppercased()
        return singleKey ? "Keyboard shortcut \(key)" : "Keyboard shortcut Command+\(key)"
    }

    static func reasonShortcutLabel(for reason: AuditReason, singleKey: Bool) -> String {
        let key = String(reason.shortcut)
        return singleKey ? "\(reason.title)  \(key)" : "\(reason.title)  ⌘\(key)"
    }

    static func reasonShortcutHint(for reason: AuditReason, singleKey: Bool) -> String {
        let key = String(reason.shortcut)
        return singleKey ? "Keyboard shortcut \(key)" : "Keyboard shortcut Command+\(key)"
    }

    var body: some View {
        @Bindable var model = model
        VStack(spacing: 0) {
            if let err = model.impressionsError {
                InlineErrorBanner(
                    error: model.impressionsUserError ?? UserFacingError(message: err, canRetry: true),
                    onRetry: { Task { await model.retryImpressions() } },
                    onDismiss: { model.dismissImpressionsError() }
                )
                .padding(.horizontal, 16)
                .padding(.vertical, 6)
            }
            if !model.skipped.isEmpty {
                // What vani could not draw this week, in its own words: a skipped
                // overlay is not an empty one.
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(Array(model.skipped.prefix(6).enumerated()), id: \.offset) { _, line in
                        Text(verbatim: "Not drawn: " + String(line.prefix(300)))
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .lineLimit(2)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 16)
                .padding(.vertical, 6)
            }
            content
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .navigationTitle("Audit")
        .toolbar {
            ToolbarItem {
                Button {
                    showDrawOptions.toggle()
                } label: {
                    Label("Draw options", systemImage: "slider.horizontal.3")
                }
                .help("Configure disagreement, near-yes, and engineering picks for the next draw")
                .popover(isPresented: $showDrawOptions, arrowEdge: .bottom) {
                    VStack(alignment: .leading, spacing: 12) {
                        Text("Draw options").font(.headline)
                        Stepper("Disagreement picks: \(model.disagree)", value: $model.disagree, in: 0...model.maxDisagree)
                            .help("Postings a teacher model wants that the engine dropped or ranked low, added to the next draw. Vani skips them, and says why, until the teacher has read the postings. Their answers stay out of every estimate.")
                            .disabled(model.loading)
                        Stepper("Near your yeses: \(model.neighbours)", value: $model.neighbours, in: 0...model.maxNeighbours)
                            .help("Postings nearest the ones you answered yes, added to the next draw. Vani skips them, and says why, until nearness orders your answers better than titles do. With the disagreement picks, at most \(AuditClient.maxDisagree). Their answers stay out of every estimate.")
                            .disabled(model.loading)
                        Stepper("Engineering picks: \(model.engineering)", value: $model.engineering, in: 0...AuditClient.maxEngineering)
                            .help("Random engineering-titled postings, kept and dropped, added to the next draw. Their answers score the auditor but stay out of the ranking estimates and the weight fit.")
                            .disabled(model.loading)
                        Divider()
                        Toggle("Single-key shortcuts (Y/M/N/S, 1–5)", isOn: $singleKeyShortcuts)
                            .help("When off, shortcuts require Command (⌘Y, ⌘M, ⌘N, ⌘S, ⌘1–⌘5) to prevent accidental triggers while typing or using voice dictation.")
                        Divider()
                        HStack {
                            Spacer()
                            Button("Vani's Defaults") { model.useVaniDefaults() }
                                .help("Forget the picks set here and use vani's own defaults: \(AuditClient.defaultDisagree) disagreement, \(AuditClient.defaultNeighbours) near your yeses, \(AuditClient.defaultEngineering) engineering. Every one is on by default.")
                                .disabled(model.loading || model.chosen.isEmpty)
                        }
                    }
                    .padding(16)
                    .frame(minWidth: 280)
                }
            }
        }
        .task { if model.session == nil, !model.loading { await model.start() } }
        .alert(
            "Audit",
            isPresented: Binding(
                get: { model.feedback == nil && model.answerError != nil },
                set: { if !$0 { model.answerError = nil } }
            )
        ) {
            if let retry = model.answerRetry {
                Button("Retry") {
                    model.answerError = nil
                    Task { await retry() }
                }
                Button("Dismiss", role: .cancel) { model.answerError = nil }
            } else {
                Button("OK", role: .cancel) { model.answerError = nil }
            }
        } message: {
            Text(verbatim: model.answerError ?? "")
        }
    }

    @ViewBuilder private var content: some View {
        if let err = model.loadError {
            Message(title: "The audit could not be read", detail: err, button: "Try Again") { Task { await model.start() } }
        } else if model.loading, model.session == nil {
            ProgressView("Drawing this week's postings…").paneColumn(maxWidth: 760)
        } else if let s = model.session {
            if s.picks.isEmpty {
                Message(title: "Nothing to audit", detail: "Every posting in the scored and dropped pools has an answer already.", button: "Check Again") { Task { await model.start() } }
            } else if s.isDone {
                Done(session: s, seed: model.seed) { Task { await model.start() } }
            } else {
                Cards(session: s, seed: model.seed, singleKeyShortcuts: singleKeyShortcuts)
            }
        } else {
            ProgressView().paneColumn(maxWidth: 760)
        }
    }
}

private struct Message: View {
    let title: String
    let detail: String
    let button: String
    let action: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text(title).font(.title3).fontWeight(.semibold)
            Text(detail).foregroundStyle(.secondary).textSelection(.enabled)
            Button(button, action: action)
        }
        .paneColumn(maxWidth: 760)
    }
}

private struct Done: View {
    let session: AuditSession
    let seed: String?
    let again: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("Audit done").font(.title3).fontWeight(.semibold)
            Text("\(session.answered) answered" + (seed.map { " (draw \($0))" } ?? ""))
                .foregroundStyle(.secondary)
            HStack(spacing: 16) {
                ForEach(AuditVerdict.allCases, id: \.self) { v in
                    Text("\(v.title): \(session.count(v))").monospacedDigit()
                }
            }
            Button("Check for More", action: again)
        }
        .paneColumn(maxWidth: 760)
    }
}

private struct Cards: View {
    @Environment(AuditModel.self) private var model
    let session: AuditSession
    let seed: String?
    let singleKeyShortcuts: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack {
                Text("Weekly audit").font(.headline)
                if let seed { Text(seed).foregroundStyle(.secondary).monospacedDigit() }
                Spacer()
                Text(session.position).foregroundStyle(.secondary).monospacedDigit()
            }
            ProgressView(value: Double(session.answered), total: Double(max(session.picks.count, 1)))
                .accessibilityLabel("Audit progress")
                .accessibilityValue("\(session.answered) of \(session.picks.count) answered")
            if let card = model.card {
                CardBody(card: card)
            } else if let err = model.cardError {
                VStack(alignment: .leading, spacing: 8) {
                    Text("This posting could not be read, and it cannot be judged unseen.").fontWeight(.medium)
                    Text(err).font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                    Button("Try Again") { Task { await model.loadCard() } }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            } else {
                ProgressView()
                    .accessibilityLabel("Loading posting")
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
            HStack(spacing: 10) {
                let modifiers = AuditView.shortcutModifiers(singleKey: singleKeyShortcuts)
                ForEach(AuditVerdict.allCases, id: \.self) { v in
                    Button {
                        Task { await model.choose(v) }
                    } label: {
                        Text(AuditView.verdictShortcutLabel(for: v, singleKey: singleKeyShortcuts))
                            .frame(maxWidth: .infinity)
                    }
                    .accessibilityLabel(v.title)
                    .accessibilityHint(AuditView.verdictShortcutHint(for: v, singleKey: singleKeyShortcuts))
                    .keyboardShortcut(KeyEquivalent(v.shortcut), modifiers: modifiers)
                    .controlSize(.large)
                    .disabled(model.card == nil || model.saving)
                }
            }
            if let pending = model.pendingVerdict {
                ReasonRow(verdict: pending, singleKeyShortcuts: singleKeyShortcuts)
            }
            Text("Would you apply to this posting? Vani's own reading is hidden so it cannot sway you.")
                .font(.caption).foregroundStyle(.secondary)
        }
        .paneColumn(maxWidth: 760, fillHeight: true)
    }
}

/// What kept a maybe or a no from a yes: Command+1–5 by default (or bare digits
/// when single-key shortcuts are enabled), Return for no reason, Escape to take
/// the verdict back. The answer is written only from here.
private struct ReasonRow: View {
    @Environment(AuditModel.self) private var model
    let verdict: AuditVerdict
    let singleKeyShortcuts: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text("\(verdict.title): what kept it from a yes?").font(.subheadline).fontWeight(.medium)
            WrapLayout(spacing: 8) {
                let modifiers = AuditView.shortcutModifiers(singleKey: singleKeyShortcuts)
                ForEach(AuditReason.allCases, id: \.self) { r in
                    Button {
                        Task { await model.giveReason(r) }
                    } label: {
                        Text(AuditView.reasonShortcutLabel(for: r, singleKey: singleKeyShortcuts))
                    }
                    .accessibilityLabel(r.title)
                    .accessibilityHint(AuditView.reasonShortcutHint(for: r, singleKey: singleKeyShortcuts))
                    .keyboardShortcut(KeyEquivalent(r.shortcut), modifiers: modifiers)
                }
                Button("No reason") { Task { await model.giveReason(nil) } }
                    .accessibilityHint("Keyboard shortcut Return")
                    .keyboardShortcut(.return, modifiers: [])
                Button("Cancel", role: .cancel) { model.cancelReason() }
                    .accessibilityHint("Keyboard shortcut Escape")
                    .keyboardShortcut(.escape, modifiers: [])
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .disabled(model.saving)
        }
        .padding(10)
        .background(.quaternary.opacity(0.5), in: RoundedRectangle(cornerRadius: 8))
    }
}

/// Untrusted board text, shown as plain text and never as Markdown or a link.
private struct CardBody: View {
    let card: AuditCard

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(verbatim: card.title).font(.title2).fontWeight(.semibold).textSelection(.enabled)
            Text(verbatim: card.company).font(.title3)
            if let loc = card.location { Text(verbatim: loc).foregroundStyle(.secondary) }
            Divider()
            ScrollView {
                Text(verbatim: card.description ?? "No description.")
                    .foregroundStyle(card.description == nil ? .secondary : .primary)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }
}
