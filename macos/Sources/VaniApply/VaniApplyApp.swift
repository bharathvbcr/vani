import AppKit
import SwiftUI
import UniformTypeIdentifiers
import VaniApplyKit

/// The process entry point: a demo bundle without a usable demo root ends here, before any store is opened.
@main
enum VaniApplyMain {
    static func main() {
        DemoMode.exitIfRefused()
        DemoMode.startFresh()
        VaniApplyApp.main()
    }
}

struct VaniApplyApp: App {
    // The delegate owns the models, so a notification click and the pipeline
    // poll reach them whether or not the window is open (Notifications.swift).
    @NSApplicationDelegateAdaptor private var delegate: AppDelegate

    var body: some Scene {
        Window("Vani Apply", id: Self.mainWindowID) {
            ContentView()
                .environment(delegate.model)
                .environment(delegate.jobs)
                .environment(delegate.audit)
                .environment(delegate.pipeline)
                .environment(delegate.doctor)
                .environment(delegate.exclusions)
                .environment(delegate.feedback)
                .frame(minWidth: 820, minHeight: 520)
                .modifier(CaptureMainWindowOpener(delegate: delegate))
        }
        .defaultSize(width: 1180, height: 760)
        .commands {
            CommandGroup(replacing: .newItem) {}
            CommandGroup(replacing: .help) {
                Button("Support Guide") { External.open(SupportLinks.supportGuide) }
                Button("Report a Bug…") { External.open(SupportLinks.reportBug) }
                Button("Security Policy") { External.open(SupportLinks.securityPolicy) }
                Divider()
                Button("Save Diagnostic Bundle…") {
                    saveDiagnosticBundle(model: delegate.model)
                }
            }
        }

        // Resume Studio: one window per job, keyed by the posting's key. Opening a job whose window is
        // already open brings that window forward; another job gets its own.
        WindowGroup("Resume Studio", id: Self.studioWindowID, for: String.self) { $key in
            if let key {
                ResumeStudioWindow(key: key)
                    .environment(delegate.model)
                    .environment(delegate.jobs)
            } else {
                Text("Open a job's Resume Studio from the Tailored resume card in Jobs.")
                    .foregroundStyle(.secondary)
                    .padding(40)
            }
        }
        .defaultSize(width: 1320, height: 840)
    }

    static let mainWindowID = "main"
    static let studioWindowID = "resume-studio"
}

/// Prompts for a save location and runs `vani support bundle --json --out <path>` off the main thread.
@MainActor
func saveDiagnosticBundle(
    model: AppModel,
    onStart: (@MainActor () -> Void)? = nil,
    onFinish: (@MainActor () -> Void)? = nil
) {
    guard let url = External.saveURL(name: "vani-support-bundle.json", types: [.json]) else { return }
    let client = model.pipelineClient
    let outPath = url.path
    onStart?()
    Task {
        let result = await BlockingWork.run { try client.supportBundle(outPath: outPath) }
        onFinish?()
        switch result {
        case let .success(reply):
            let warnings = reply.warnings ?? []
            if warnings.isEmpty {
                model.notice = "Saved redacted diagnostic bundle to \(url.lastPathComponent) (\(reply.bytes) bytes)."
            } else {
                model.notice = "Saved diagnostic bundle to \(url.lastPathComponent) (\(reply.bytes) bytes). \(warnings.joined(separator: " "))"
            }
            External.reveal([url])
        case let .failure(err):
            model.actionError = "Could not save diagnostic bundle: \(err)"
        }
    }
}

/// Hands the delegate SwiftUI's window opener, which only a view can read, so a
/// notification click can reopen the window after it was closed.
private struct CaptureMainWindowOpener: ViewModifier {
    let delegate: AppDelegate
    @Environment(\.openWindow) private var openWindow

    func body(content: Content) -> some View {
        content.onAppear {
            let open = openWindow
            delegate.openMainWindow = { open(id: VaniApplyApp.mainWindowID) }
            // The Tailored resume card's Open Studio: a window per job key, an open one brought forward.
            delegate.jobs.resume.openStudio = { key in open(id: VaniApplyApp.studioWindowID, value: key) }
        }
    }
}

enum Pane: String, CaseIterable, Identifiable {
    case home = "Home", jobs = "Jobs", audit = "Audit", pipeline = "Pipeline", answers = "Answers", activity = "Activity", browsers = "Browsers", settings = "Settings"
    var id: String { rawValue }
    var symbol: String {
        switch self {
        case .home: "house"
        case .jobs: "briefcase"
        case .audit: "checkmark.circle"
        case .pipeline: "waveform.path.ecg"
        case .answers: "text.bubble"
        case .activity: "clock.arrow.circlepath"
        case .browsers: "safari"
        case .settings: "gearshape"
        }
    }
}

struct ContentView: View {
    @Environment(AppModel.self) private var model
    @Environment(PipelineModel.self) private var pipeline
    @Environment(FeedbackCoordinator.self) private var feedback

    var body: some View {
        @Bindable var model = model
        NavigationSplitView {
            List(Pane.allCases, selection: $model.pane) { s in
                HStack {
                    Label(s.rawValue, systemImage: s.symbol)
                    if s == .pipeline, let badge = pipelineBadge {
                        Spacer()
                        Image(systemName: badge.symbol).foregroundStyle(badge.color)
                            .accessibilityLabel(badge.help)
                            .help(badge.help)
                    }
                }
                .tag(s)
            }
            .demoAnchor("app.sidebar")
            .navigationSplitViewColumnWidth(min: 160, ideal: 180)
        } detail: {
            VStack(spacing: 0) {
                if let failure = model.storeFailure {
                    StoreErrorBanner(message: failure.message, detail: failure.technicalDetail)
                }
                switch model.pane ?? .home {
                case .home: HomeView(section: $model.pane).demoSurface("home").demoRegion("home.content")
                case .jobs: JobsView().demoSurface("jobs")
                case .audit: AuditView().demoSurface("audit").demoRegion("audit.content")
                case .pipeline: PipelineView().demoSurface("pipeline").demoRegion("pipeline.content")
                case .answers: AnswersView().demoSurface("answers").demoRegion("answers.content")
                case .activity: ActivityView().demoSurface("activity").demoRegion("activity.content")
                case .browsers: BrowsersView().demoSurface("browsers").demoRegion("browsers.content")
                case .settings: SettingsView().demoSurface("settings").demoRegion("settings.content")
                }
            }
            // Every pane fills the column from the top. Without this a pane with
            // no greedy child (an empty list, an unavailable view) is sized to its
            // content and centred, so the layout jumps when switching panes or tabs.
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        }
        .feedbackHost(feedback)
        .sheet(isPresented: $model.showOnboardingWizard) {
            OnboardingWizardSheet()
        }
        .demoLinks()
    }
}

extension ContentView {
    /// The sidebar mark for the Pipeline row: nothing while healthy or unread.
    fileprivate var pipelineBadge: (symbol: String, color: Color, help: String)? {
        switch pipeline.health {
        case .problem?: ("xmark.circle.fill", .problem, "The pipeline needs attention")
        case .warning?: ("exclamationmark.triangle.fill", .warning, "The pipeline needs a look")
        case .healthy?, nil: nil
        }
    }
}

struct StoreErrorBanner: View {
    @Environment(AppModel.self) private var model
    @Environment(FeedbackCoordinator.self) private var feedback: FeedbackCoordinator?
    let message: String
    /// The raw failure, bounded (UserFacingError.maxTechnicalDetailLength), for diagnosis.
    var detail: String? = nil

    var body: some View {
        HStack(alignment: .top) {
            Image(systemName: "exclamationmark.triangle.fill").foregroundStyle(.warning)
            VStack(alignment: .leading, spacing: 4) {
                Text(verbatim: message).textSelection(.enabled)
                Text("Editing is paused so nothing overwrites your answers.").foregroundStyle(.secondary)
                if let detail, !detail.isEmpty {
                    DisclosureGroup("Details") {
                        Text(verbatim: detail)
                            .font(.caption.monospaced())
                            .foregroundStyle(.secondary)
                            .textSelection(.enabled)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .font(.caption)
                    .accessibilityIdentifier("store.errorDetails")
                }
            }
            Spacer()
            if model.store != nil {
                Button("Retry") { model.reload() }
                Button("Move Aside and Start Empty") {
                    let request = DestructiveActionRequest(
                        title: "Move aside the answer bank and start empty?",
                        message: "The unreadable bank file will be renamed in the store folder and Vani Apply will open an empty answer bank.",
                        confirmLabel: "Move Aside and Start Empty"
                    ) {
                        model.quarantineCorruptBank()
                    }
                    if let feedback {
                        feedback.confirm(request)
                    } else {
                        model.quarantineCorruptBank()
                    }
                }
            }
        }
        .padding(10)
        .background(Color.warning.opacity(0.12))
    }
}
