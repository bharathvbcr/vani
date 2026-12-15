import Foundation
import XCTest
@testable import VaniApplyKit

/// The replies of `vani config target-summary`, `vani watchlist add|remove --json` and the
/// `target_summary` facet of `vani status --json`, in the shape Go writes them
/// (cmd/vani/configsummary.go, watchlist.go, summarycheck.go). Names and terms are synthetic.
final class TargetSummaryTests: XCTestCase {
    func testDecodesTheReply() throws {
        let json = """
        {"target_summary":"Early-career systems roles","max_bytes":4096,\
        "identifying_words_path":"/s/tracks/identifying-words.txt","identifying_words_ok":true}
        """
        let s = try JSONDecoder().decode(TargetSummary.self, from: Data(json.utf8))
        XCTAssertEqual(s.text, "Early-career systems roles")
        XCTAssertEqual(s.maxBytes, 4096)
        XCTAssertEqual(s.identifyingWordsPath, "/s/tracks/identifying-words.txt")
        XCTAssertTrue(s.identifyingWordsOK)
        XCTAssertFalse(s.identifyingWordsMissing)
        XCTAssertNil(s.identifyingWordsReason)
    }

    func testDecodesAMissingListAndAnEmptySummary() throws {
        // Go writes the missing flag and the reason only when they apply, and an unset summary as "".
        let json = """
        {"target_summary":"","max_bytes":4096,"identifying_words_path":"/s/tracks/identifying-words.txt",\
        "identifying_words_ok":false,"identifying_words_missing":true,\
        "identifying_words_reason":"identifying-words.txt does not exist at /s/tracks/identifying-words.txt"}
        """
        let s = try JSONDecoder().decode(TargetSummary.self, from: Data(json.utf8))
        XCTAssertEqual(s.text, "")
        XCTAssertFalse(s.identifyingWordsOK)
        XCTAssertTrue(s.identifyingWordsMissing)
        XCTAssertNotNil(s.identifyingWordsReason)
    }

    func testAnEmptyObjectIsNotReady() throws {
        let s = try JSONDecoder().decode(TargetSummary.self, from: Data("{}".utf8))
        XCTAssertEqual(s.text, "")
        XCTAssertFalse(s.identifyingWordsOK)
    }

    func testStatusFacetDecodes() throws {
        let json = """
        {"version":1,"generated_at":"2026-10-14T00:00:00Z","state_dir":"/s","config":{"ok":true,"boards":1},\
        "ledger":{"ok":true,"exists":false,"path":"/s","total":0,"by_status":{}},"last_run":{"ok":true,"state":"none"},\
        "schedule":{"ok":true},"backends":{"ok":true,"day":"2026-10-14","items":[]},\
        "decide":{"ok":true,"local_configured":false,"lappi_configured":false},\
        "target_summary":{"ok":false,"reason":"identifying-words.txt does not exist"}}
        """
        let s = try JobsClient.decoder.decode(PipelineStatus.self, from: Data(json.utf8))
        XCTAssertEqual(s.targetSummary, PipelineStatus.TargetSummaryStatus(ok: false, reason: "identifying-words.txt does not exist"))
    }

    /// `watchlist remove --json` says `removed` with the board as an object, not a flag.
    func testRemoveReplyDecodesTheBoardObject() throws {
        let json = #"{"removed":{"ats":"gh","token":"acme","company":"Acme"},"postings":"close"}"#
        let r = try JSONDecoder().decode(WatchlistRemoveReply.self, from: Data(json.utf8))
        XCTAssertEqual(r.removed.ats, "gh")
        XCTAssertEqual(r.removed.token, "acme")
    }

    func testAddReplyDecodesTheBoard() throws {
        let json = #"{"board":{"ats":"lv","token":"example","company":"Example Co"}}"#
        let r = try JSONDecoder().decode(WatchlistAddReply.self, from: Data(json.utf8))
        XCTAssertEqual(r.board.company, "Example Co")
    }
}
