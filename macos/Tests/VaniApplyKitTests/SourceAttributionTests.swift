import Foundation
import XCTest
@testable import VaniApplyKit

final class SourceAttributionTests: XCTestCase {
    private func makeJob(key: String, source: String?, sourceNote: String?) throws -> Job {
        var rowDict: [String: Any] = [
            "v": JobRow.supportedVersion,
            "key": key,
            "title": "Software Engineer",
            "company": "Acme",
            "status": "scored",
            "status_label": "Scored",
            "relevance": 80.0,
            "priority": 75.0,
            "similar": 0,
        ]
        if let source { rowDict["source"] = source }
        if let sourceNote { rowDict["source_note"] = sourceNote }
        let rowData = try JSONSerialization.data(withJSONObject: rowDict)
        let row = try JSONDecoder().decode(JobRow.self, from: rowData)
        var job = Job(key: key, company: "Acme", title: "Software Engineer", status: "scored")
        job.row = row
        return job
    }

    func testDeduplicatedNotesPreservesFirstSeenOrderAndRemovesDuplicates() throws {
        let diceNote = "Dice AI notice from contract"
        let adzunaNote = "Jobs by Adzuna (contract)"
        let jobs = [
            try makeJob(key: "gh:acme:1", source: nil, sourceNote: nil),
            try makeJob(key: "dc:board:1", source: "Dice", sourceNote: diceNote),
            try makeJob(key: "dc:board:2", source: "Dice", sourceNote: diceNote),
            try makeJob(key: "ad:board:1", source: "Adzuna", sourceNote: adzunaNote),
            try makeJob(key: "ad:board:2", source: "Adzuna", sourceNote: "  \(adzunaNote)  "),
            try makeJob(key: "hm:board:1", source: "Himalayas", sourceNote: "   "),
        ]
        XCTAssertEqual(SourceAttribution.deduplicatedNotes(for: jobs), [diceNote, adzunaNote])
    }

    func testDeduplicatedNotesReflectsFilteredRows() throws {
        let adzunaOnly = [
            try makeJob(key: "ad:board:1", source: "Adzuna", sourceNote: "Jobs by Adzuna (the Adzuna API, adzuna.com)."),
        ]
        XCTAssertEqual(SourceAttribution.deduplicatedNotes(for: adzunaOnly), ["Jobs by Adzuna (the Adzuna API, adzuna.com)."])
        XCTAssertEqual(SourceAttribution.deduplicatedNotes(for: []), [])
    }

    func testAccessibilityLabelIncludesSourceAndNote() {
        let label = SourceAttribution.accessibilityLabel(source: "Dice", note: "Retrieved with AI")
        XCTAssertEqual(label, "via Dice, Retrieved with AI")
        XCTAssertEqual(SourceAttribution.accessibilityLabel(source: "Himalayas", note: nil), "via Himalayas")
        XCTAssertNil(SourceAttribution.accessibilityLabel(source: nil, note: nil))
        XCTAssertNil(SourceAttribution.accessibilityLabel(source: "  ", note: "  "))
    }

    func testGoldenDiceRowProducesVisibleAttributionAndAccessibilityText() throws {
        let url = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("internal/jobview/testdata/rows.golden.json")
        struct Golden: Decodable { let rows: [JobRow] }
        let golden = try JSONDecoder().decode(Golden.self, from: Data(contentsOf: url))
        let diceRow = try XCTUnwrap(golden.rows.first { $0.key.hasPrefix("dc:") })
        var job = Job(key: diceRow.key, company: diceRow.company, title: diceRow.title, status: diceRow.status)
        job.row = diceRow

        XCTAssertEqual(SourceAttribution.rowLabel(source: job.source), "via Dice")
        let note = try XCTUnwrap(SourceAttribution.rowNote(note: job.sourceNote))
        XCTAssertTrue(note.contains("AI"))
        let a11y = try XCTUnwrap(SourceAttribution.accessibilityLabel(source: job.source, note: job.sourceNote))
        XCTAssertTrue(a11y.contains("via Dice"))
        XCTAssertTrue(a11y.contains(note))
        XCTAssertEqual(SourceAttribution.deduplicatedNotes(for: [job, job]), [note])
    }
}
