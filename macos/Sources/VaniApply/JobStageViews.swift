import SwiftUI
import VaniApplyKit

/// One-click stages for an applied job (screening to withdrawn): a button for each, the current one tinted,
/// and one that sets the stage back to plain applied. The job stays Applied at every stage.
struct JobStageRow: View {
    @Environment(JobsModel.self) private var jobs
    @Environment(\.colorScheme) private var colorScheme
    @Environment(\.colorSchemeContrast) private var colorSchemeContrast
    let job: Job

    var body: some View {
        WrapLayout(spacing: 6) {
            Text("Stage").font(.callout).foregroundStyle(.secondary)
            ForEach(JobStage.allCases, id: \.self) { s in
                let isActive = job.stage == s
                let isBlocked = JobStageViews.blocked(s, from: job.stage)
                Button {
                    Task { await jobs.setStage(job.key, s) }
                } label: {
                    HStack(spacing: 4) {
                        if isActive {
                            Image(systemName: JobStageViews.activeSymbol)
                                .font(.caption2.weight(.bold))
                                .accessibilityHidden(true)
                        }
                        Text(s.title)
                            .fontWeight(isActive ? .semibold : .regular)
                    }
                }
                .buttonStyle(.bordered)
                .tint(isActive ? JobStageViews.tint(s) : nil)
                .overlay {
                    if isActive {
                        RoundedRectangle(cornerRadius: 6)
                            .strokeBorder(
                                JobStageViews.activeBorderColor(s, colorScheme: colorScheme, contrast: colorSchemeContrast),
                                lineWidth: colorSchemeContrast == .increased ? 2 : 1.5
                            )
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .accessibilitySelectable(isActive)
                .disabled(isBlocked)
                .help(isBlocked
                      ? "This application is already \(job.stage?.rawValue ?? ""); set it back first."
                      : "Record that this application is \(s.rawValue)")
            }
            if job.stage != nil {
                Button("Undo", systemImage: "arrow.uturn.backward") { Task { await jobs.setStage(job.key, nil) } }
                    .buttonStyle(.borderless)
                    .help("Set the stage back to Applied")
            }
            if let f = job.furthestStage, job.stage?.isTerminal == true {
                Text("Reached \(f.rawValue)").font(.callout).foregroundStyle(.secondary)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .controlSize(.small)
    }
}

/// The same actions in the row's context menu.
struct JobStageMenu: View {
    @Environment(JobsModel.self) private var jobs
    let job: Job

    var body: some View {
        Menu("Stage", systemImage: "flag") {
            ForEach(JobStage.allCases, id: \.self) { s in
                Button(s.title, systemImage: job.stage == s ? "checkmark" : "circle") {
                    Task { await jobs.setStage(job.key, s) }
                }
                .disabled(JobStageViews.blocked(s, from: job.stage))
            }
            if job.stage != nil {
                Divider()
                Button("Set Back to Applied", systemImage: "arrow.uturn.backward") {
                    Task { await jobs.setStage(job.key, nil) }
                }
            }
        }
    }
}

enum JobStageViews {
    /// Non-color active indicator paired with the active stage button in `JobStageRow`.
    static let activeSymbol = "checkmark"

    /// vani refuses to swap rejected and withdrawn (marks.CheckTransition); the buttons say so up front.
    static func blocked(_ next: JobStage, from current: JobStage?) -> Bool {
        guard let current else { return false }
        return current.isTerminal && next.isTerminal && current != next
    }

    static func tint(_ s: JobStage) -> Color {
        switch s {
        case .screening, .interview: SemanticTone.info.foreground
        case .offer: SemanticTone.healthy.foreground
        case .rejected: SemanticTone.problem.foreground
        case .withdrawn: SemanticTone.neutral.foreground
        }
    }

    /// High-contrast border color for the active stage button so every stage,
    /// including `.withdrawn`, remains clearly distinct from inactive buttons.
    static func activeBorderColor(_ s: JobStage, colorScheme: ColorScheme, contrast: ColorSchemeContrast) -> Color {
        switch s {
        case .screening, .interview:
            return AccessibleStatusTone.info.borderColor(for: colorScheme, contrast: contrast)
        case .offer:
            return AccessibleStatusTone.success.borderColor(for: colorScheme, contrast: contrast)
        case .rejected:
            return AccessibleStatusTone.error.borderColor(for: colorScheme, contrast: contrast)
        case .withdrawn:
            return Color.primary
        }
    }
}
