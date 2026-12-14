import SwiftUI
import VaniApplyKit

/// Reusable SwiftUI attribution component for job cards and posting detail views.
/// Displays both the board tag ("via Dice") and any required attribution note visibly
/// (never hidden in a hover-only tooltip) and exposes the full attribution to accessibility.
struct SourceAttributionBadge: View {
    enum Style {
        /// Compact card layout for `JobRow` in the Jobs list.
        case card
        /// Expanded layout for `JobDetailContent` header.
        case detail
    }

    let source: String?
    let note: String?
    var style: Style = .card

    var body: some View {
        let label = SourceAttribution.rowLabel(source: source)
        let visibleNote = SourceAttribution.rowNote(note: note)
        if label != nil || visibleNote != nil {
            VStack(alignment: style == .card ? .trailing : .leading, spacing: 2) {
                if let label {
                    Text(verbatim: label)
                        .font(style == .card ? .caption2.weight(.medium) : .caption.weight(.semibold))
                        .foregroundStyle(.secondary)
                }
                if let visibleNote {
                    Text(verbatim: visibleNote)
                        .font(style == .card ? .caption2 : .caption)
                        .foregroundStyle(.secondary)
                        .multilineTextAlignment(style == .card ? .trailing : .leading)
                        .lineLimit(style == .card ? 2 : nil)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
            .accessibilityElement(children: .combine)
            .accessibilityLabel(SourceAttribution.accessibilityLabel(source: source, note: note) ?? "")
        }
    }
}

/// Reusable deduplicated footer strip for the Jobs list.
/// Pinned outside the `List` scroll view so active board notices (Dice, Adzuna, etc.)
/// remain visible whenever any matching row is rendered, even under filtered or scrolled views.
struct SourceAttributionFooter: View {
    let notes: [String]

    var body: some View {
        if !notes.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                ForEach(notes, id: \.self) { note in
                    Text(verbatim: note)
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 10)
            .padding(.vertical, 6)
            .background(Color.secondary.opacity(0.06))
            .accessibilityElement(children: .combine)
            .accessibilityLabel("Job board notices: " + notes.joined(separator: " "))
            .accessibilityIdentifier("jobs.sourceAttributionFooter")
            Divider()
        }
    }
}
