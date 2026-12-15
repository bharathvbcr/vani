import Foundation

/// Pure presentation helpers for job-board attribution in the macOS app.
/// Never duplicates board notice strings (diceNote, adzunaNote); every label and note
/// comes directly from Go's `posting.SourceOf` contract carried on `Job.source` and `Job.sourceNote`.
public enum SourceAttribution {
    /// Visible source tag ("via Dice"), or nil when the posting is from an employer's own board.
    public static func rowLabel(source: String?) -> String? {
        guard let trimmed = source?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return "via \(trimmed)"
    }

    /// Trimmed board attribution note when present and non-empty.
    public static func rowNote(note: String?) -> String? {
        guard let trimmed = note?.trimmingCharacters(in: .whitespacesAndNewlines), !trimmed.isEmpty else {
            return nil
        }
        return trimmed
    }

    /// Combined attribution text for VoiceOver / accessibility labels.
    /// Includes both the source tag and the full board attribution note when present.
    public static func accessibilityLabel(source: String?, note: String?) -> String? {
        let parts = [rowLabel(source: source), rowNote(note: note)].compactMap { $0 }
        guard !parts.isEmpty else { return nil }
        return parts.joined(separator: ", ")
    }

    /// Distinct non-empty board attribution notes for the currently rendered jobs, in first-seen order.
    /// Matches the deduplicated footer pattern in `internal/digest/digest.go` (`posting.SourceNotes`).
    public static func deduplicatedNotes(for jobs: [Job]) -> [String] {
        var seen: Set<String> = []
        var out: [String] = []
        for job in jobs {
            guard let note = rowNote(note: job.sourceNote), !seen.contains(note) else { continue }
            seen.insert(note)
            out.append(note)
        }
        return out
    }
}
