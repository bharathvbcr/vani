import SwiftUI
import VaniApplyKit

/// Preview of a validated bank import before anything is written to BankStore.
/// Displays only counts and non-sensitive (`.standard`) question keys — never answer values
/// or self-identification/secret entries.
struct ImportPreviewSheet: View {
    let pending: AppModel.PendingImport
    /// Exports the current bank to a file chosen by the user. Returns true if saved, false if cancelled/failed.
    let onExportCurrent: () -> Bool
    let onConfirm: () async -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var exportBeforeReplacing = false
    @State private var busy = false

    private static let keyPreviewLimit = 8

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            VStack(alignment: .leading, spacing: 4) {
                Text("Preview Bank Import").font(.headline)
                Text("Replacing \(pending.diff.currentTotal) current answer\(plural(pending.diff.currentTotal)) with \(pending.diff.incomingTotal) incoming from \u{201C}\(pending.fileName)\u{201D}.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            VStack(spacing: 0) {
                diffRow(label: "Added", count: pending.diff.added, systemImage: "plus.circle.fill", color: .green)
                Divider()
                diffRow(label: "Updated", count: pending.diff.updated, systemImage: "pencil.circle.fill", color: .orange)
                Divider()
                diffRow(label: "Unchanged", count: pending.diff.unchanged, systemImage: "equal.circle", color: .secondary)
                Divider()
                diffRow(label: "Removed", count: pending.diff.removed, systemImage: "minus.circle.fill", color: .red)
            }
            .background(.quaternary.opacity(0.35), in: .rect(cornerRadius: 8))

            if pending.droppedSecret > 0 {
                Label(
                    "\(pending.droppedSecret) secret-looking answer\(plural(pending.droppedSecret)) filtered out and will not be imported.",
                    systemImage: "lock.shield"
                )
                .font(.caption)
                .foregroundStyle(.secondary)
            }

            if pending.diff.settingsChanged {
                Label("Bank settings (self-ID opt-in or disabled sites) also differ in this file.", systemImage: "slider.horizontal.3")
                    .font(.caption)
                    .foregroundStyle(.secondary)
            }

            if hasNonSensitiveKeyPreview {
                DisclosureGroup("Changed question keys") {
                    ScrollView {
                        VStack(alignment: .leading, spacing: 8) {
                            keyGroup(title: "Added", keys: pending.diff.nonSensitiveAddedKeys, color: .green)
                            keyGroup(title: "Updated", keys: pending.diff.nonSensitiveUpdatedKeys, color: .orange)
                            keyGroup(title: "Removed", keys: pending.diff.nonSensitiveRemovedKeys, color: .red)
                        }
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.top, 4)
                    }
                    .frame(maxHeight: 140)
                }
                .font(.callout)
            }

            Toggle("Export current bank before replacing", isOn: $exportBeforeReplacing)
                .disabled(busy)

            Text("Only counts and non-sensitive question keys are shown here. You can also undo this import from Settings during this session.")
                .font(.caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)

            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                    .keyboardShortcut(.cancelAction)
                    .disabled(busy)
                Button("Replace Bank") { commit() }
                    .keyboardShortcut(.defaultAction)
                    .disabled(busy)
            }
        }
        .padding(20)
        .frame(width: 460)
    }

    private var hasNonSensitiveKeyPreview: Bool {
        !pending.diff.nonSensitiveAddedKeys.isEmpty
            || !pending.diff.nonSensitiveUpdatedKeys.isEmpty
            || !pending.diff.nonSensitiveRemovedKeys.isEmpty
    }

    private func diffRow(label: String, count: Int, systemImage: String, color: Color) -> some View {
        HStack {
            Label(label, systemImage: systemImage)
                .foregroundStyle(count > 0 ? color : .secondary)
            Spacer()
            Text("\(count)")
                .monospacedDigit()
                .fontWeight(count > 0 ? .semibold : .regular)
                .foregroundStyle(count > 0 ? .primary : .secondary)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }

    @ViewBuilder
    private func keyGroup(title: String, keys: [String], color: Color) -> some View {
        if !keys.isEmpty {
            VStack(alignment: .leading, spacing: 2) {
                Text("\(title) (\(keys.count))")
                    .font(.caption)
                    .fontWeight(.semibold)
                    .foregroundStyle(color)
                ForEach(keys.prefix(Self.keyPreviewLimit), id: \.self) { key in
                    Text(verbatim: "• \(key)")
                        .font(.caption)
                        .foregroundStyle(.primary)
                        .lineLimit(1)
                }
                if keys.count > Self.keyPreviewLimit {
                    Text("and \(keys.count - Self.keyPreviewLimit) more…")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
            }
        }
    }

    private func commit() {
        guard !busy else { return }
        if exportBeforeReplacing && !onExportCurrent() {
            return
        }
        busy = true
        Task {
            await onConfirm()
            busy = false
            dismiss()
        }
    }

    private func plural(_ n: Int) -> String { n == 1 ? "" : "s" }
}
