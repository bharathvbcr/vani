import Foundation
import XCTest
@testable import VaniApplyKit

/// Copy failures: the button's rule, the per-board line, and the call to
/// `vani runs failures --json` whose text is what gets copied. The report text
/// itself is vani's (Go tests hold its bounds); here it is only carried.

private func decodeRun(_ json: String) throws -> PipelineStatus.LastRun {
    try JobsClient.decoder.decode(PipelineStatus.LastRun.self, from: Data(json.utf8))
}

/// A stand-in `vani` answering `runs failures --json` with `reply`, or `body`'s own behaviour.
private func fakeRunsVani(_ t: XCTestCase, reply: String = "", status: Int32 = 0, body: String = "") throws -> URL {
    let url = try tempDir(t).appendingPathComponent("vani")
    let script = """
    #!/bin/sh
    echo "$*|$VANI_STATE_DIR" >> "$(dirname "$0")/calls.txt"
    [ "$*" = "runs failures --json" ] || { printf '{"error":"unexpected arguments: %s"}\\n' "$*"; exit 1; }
    \(body)
    cat <<'EOF'
    \(reply)
    EOF
    exit \(status)
    """
    try Data(script.utf8).write(to: url)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    return url
}

private let okReply = #"{"version":1,"id":"20261022T090000.123Z-4242","source":"last","has_failures":true,"text":"Vani run report\nRun: 20261022T090000.123Z-4242\nFailed boards (1 of 3):\neightfold:microsoft (Microsoft): list: http 429\n"}"#

final class RunFailuresTests: XCTestCase {
    // MARK: the button's rule

    func testNothingFailedHidesTheButton() throws {
        let quiet = [
            #"{"ok":true,"state":"ok"}"#,
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"items":[{"ats":"gh","token":"a","outcome":"read","listed":3}]}}"#,
            // Skipped is not failed; a cancelled run with no error is the owner's own stop.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":0,"failed":0,"skipped":1,"listed":0,"items":[{"ats":"pg","token":"a","outcome":"skipped","error":"disabled"}]}}"#,
            #"{"ok":true,"state":"cancelled"}"#,
            #"{"ok":true,"state":"running"}"#,
            #"{"ok":true,"state":"none"}"#,
            #"{"ok":true,"state":"ok","backend_errors":{"causes":[]}}"#,
            // A last run vani could not read has nothing to report; the facet says why.
            #"{"ok":false,"reason":"run record is corrupt","state":"unknown"}"#,
            // A stage that ran and finished, including an empty object, is not a failure.
            #"{"ok":true,"state":"ok","shadow":{}}"#,
            #"{"ok":true,"state":"ok","exclusions":{"dropped":2,"reopened":1}}"#,
            #"{"ok":true,"state":"ok","logos":{"fetched":1,"fresh":3}}"#,
            #"{"ok":true,"state":"ok","near_dup":{"records":4,"compared":4}}"#,
            #"{"ok":true,"state":"ok","log_dropped":0}"#,
            #"{"ok":true,"state":"ok","semantic":{"ran":true,"scored":3,"cached":1}}"#,
            #"{"ok":true,"state":"ok","semantic":{"ran":true,"note":"kept postings not warmed: semantic.warm_per_run was spent before the advance phase"}}"#,
            #"{"ok":true,"state":"ok","advance":{"eligible":1,"limit":10,"attempted":1,"unread":0,"failed":0,"deferred":0,"fail_open":{"coverage_unknown":4}}}"#,
            #"{"ok":true,"state":"ok","advance":{"eligible":1,"limit":10,"attempted":1,"unread":0,"failed":0,"deferred":0,"notes":{"below_floor":3,"budget_spent":2}}}"#,
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"deferred":4,"pay_skipped":2,"gone":1}}"#,
            // Postings held through an earlier mass absence, and rows the drop policy
            // rejected before a detail request, are shown and are not failures.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"held":42,"prefiltered":9,"stale_count":0}}"#,
            // Postings still in a mass hold (an attention line) and deaths that wait a read
            // after a long gap are shown and are not failures.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"held":20,"mass_held_count":1,"mass_held_postings":20,"deaths_deferred":4,"mass_held":[{"ats":"gh","token":"snap","held":20,"until":"2026-11-26T09:00:00Z"}]}}"#,
            // Ongoing board problems (an attention line, never a failure): stale boards,
            // a skipped board, a listing short for days and a deferred backlog with
            // the dates board health keeps for them.
            #"{"ok":true,"state":"ok","boards":{"configured":3,"read":2,"failed":0,"skipped":1,"listed":3,"stale_count":2,"short":4,"deferred":1,"items":[{"ats":"wd","token":"a/B","outcome":"read","listed":3,"short":4,"short_since":"2026-11-08T09:00:00Z","deferred":1,"deferred_since":"2026-11-01T09:00:00Z"},{"ats":"pg","token":"h","outcome":"skipped"}]}}"#,
            // A new mass marking (a board that lists short marks what it leaves out every
            // day) and the deaths after a short listing's hold are an attention line, not
            // failures. Deaths after a true mass hold still are (below).
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":0,"mass":1,"mass_marked":42,"items":[{"ats":"wd","token":"snap/snap","outcome":"read","listed":0}]}}"#,
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":5,"short_dead":3}}"#,
            // A freeze a clock set back by days causes kills nothing: attention, not a failure
            // (vani counts it in clock_set_back, apart from the failing clock_behind).
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":0,"clock_set_back":1,"items":[{"ats":"gh","token":"x","outcome":"read","listed":0,"clock_behind":true,"clock_set_back":true}]}}"#,
            // A short listing is kept by design: shown, never a failure.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"short":12,"items":[{"ats":"wd","token":"a/B","outcome":"read","listed":3,"short":12}]}}"#,
            #"{"ok":true,"state":"ok","near_dup":{"similarity_note":"vector cache off"}}"#,
            #"{"ok":true,"state":"ok","shadow":{"errors":0,"busy_skips":0}}"#,
            #"{"ok":true,"state":"ok","explain":{}}"#,
            #"{"ok":true,"state":"ok","advance":{"eligible":0,"limit":0,"attempted":0,"unread":0,"failed":0,"deferred":0,"fail_open":{},"notes":{}}}"#,
        ]
        for json in quiet {
            XCTAssertFalse(try decodeRun(json).hasFailures, json)
        }
    }

    /// A board that listed fewer jobs than it counts is named with the count,
    /// as `vani runs show` names it; boards past the bound and rows on boards the
    /// record does not keep are counted, not dropped. No short listing, no line.
    func testShortListingIsNamedPerBoard() throws {
        let one = try decodeRun(#"{"ok":true,"state":"ok","boards":{"configured":2,"read":2,"failed":0,"skipped":0,"listed":187,"short":63,"items":[{"ats":"wd","token":"acme/External","company":"Acme","outcome":"read","listed":137,"short":63},{"ats":"gh","token":"fine","outcome":"read","listed":50}]}}"#)
        let boards = try XCTUnwrap(one.boards)
        XCTAssertEqual(boards.short, 63)
        XCTAssertEqual(boards.items.first?.short, 63)
        XCTAssertEqual(boards.shortSummary, "63 counted jobs not listed: wd:acme/External (Acme): 63")
        XCTAssertEqual(boards.fetchSummary, "63 counted but not listed")

        var items: [String] = []
        for i in 0..<7 { items.append(#"{"ats":"wd","token":"t\#(i)/S","outcome":"read","short":2}"#) }
        let many = try decodeRun(#"{"ok":true,"state":"ok","boards":{"configured":8,"read":8,"failed":0,"skipped":0,"listed":0,"short":23,"unrecorded":1,"items":["# + items.joined(separator: ",") + "]}}")
        let summary = try XCTUnwrap(many.boards?.shortSummary)
        XCTAssertTrue(summary.hasPrefix("23 counted jobs not listed: wd:t0/S: 2"), summary)
        XCTAssertTrue(summary.contains("2 more boards: 4"), summary)
        XCTAssertTrue(summary.contains("9 on boards the record does not keep"), summary)
        XCTAssertFalse(summary.contains("t5/S"), summary)

        XCTAssertNil(try decodeRun(#"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3}}"#).boards?.shortSummary)

        // The largest gap is named first, ahead of routine one-row gaps.
        var mixed: [String] = []
        for i in 0..<6 { mixed.append(#"{"ats":"wd","token":"small\#(i)/S","outcome":"read","short":1}"#) }
        mixed.append(#"{"ats":"wd","token":"big/S","outcome":"read","short":60}"#)
        let ordered = try decodeRun(#"{"ok":true,"state":"ok","boards":{"configured":7,"read":7,"failed":0,"skipped":0,"listed":0,"short":66,"items":["# + mixed.joined(separator: ",") + "]}}")
        XCTAssertTrue(try XCTUnwrap(ordered.boards?.shortSummary).hasPrefix("66 counted jobs not listed: wd:big/S: 60, wd:small0/S: 1"))
    }

    func testEachKindOfFailureShowsTheButton() throws {
        let failing = [
            #"{"ok":true,"state":"failed","stage":"pipeline","error":"boom"}"#,
            #"{"ok":true,"state":"failed"}"#,
            #"{"ok":true,"state":"interrupted"}"#,
            #"{"ok":true,"state":"cancelled","error":"context canceled"}"#,
            // A board that failed under a run that still counts as ok.
            #"{"ok":true,"state":"ok","boards":{"configured":3,"read":2,"failed":1,"skipped":0,"listed":9,"items":[{"ats":"wd","token":"x","outcome":"failed","error":"429"}]}}"#,
            // A board a host's rate limit stopped, recorded by a vani whose counts omit it.
            #"{"ok":true,"state":"ok","boards":{"configured":2,"read":1,"failed":0,"skipped":0,"listed":9,"items":[{"ats":"ef","token":"microsoft.com","outcome":"rate_limited","error":"rate limited by apply.careers.microsoft.com (HTTP 429), retry next run"}]}}"#,
            // The counts say a board failed though the items were bounded away.
            #"{"ok":true,"state":"ok","boards":{"configured":3,"read":2,"failed":1,"skipped":0,"listed":9,"items":[]}}"#,
            #"{"ok":true,"state":"ok","backend_errors":{"causes":[{"backend":"openrouter","count":2,"example":"402"}]}}"#,
            #"{"ok":true,"state":"ok","backend_errors":{"unrecorded":3}}"#,
            #"{"ok":true,"state":"ok","impressions_error":"could not record what the digest showed"}"#,
            #"{"ok":true,"state":"ok","log_dropped":3}"#,
            #"{"ok":true,"state":"ok","shadow":{"local":"bind: address in use"}}"#,
            #"{"ok":true,"state":"ok","exclusions":{"unread":1}}"#,
            #"{"ok":true,"state":"ok","exclusions":{"body_unavailable":2}}"#,
            #"{"ok":true,"state":"ok","logos":{"failed":1,"example":"cdn.example"}}"#,
            #"{"ok":true,"state":"ok","logos":{"state_reset":"state.json was unreadable"}}"#,
            #"{"ok":true,"state":"ok","near_dup":{"partial":true}}"#,
            #"{"ok":true,"state":"ok","near_dup":{"similarity_errors":2}}"#,
            #"{"ok":true,"state":"ok","near_dup":{"similarity_off":"cosine off, shingles only"}}"#,
            #"{"ok":true,"state":"ok","shadow":{"errors":1}}"#,
            #"{"ok":true,"state":"ok","shadow":{"busy_skips":2}}"#,
            #"{"ok":true,"state":"ok","shadow":{"note":"lappi disabled"}}"#,
            #"{"ok":true,"state":"ok","semantic":{"unavailable":true}}"#,
            #"{"ok":true,"state":"ok","semantic":{"failed":1}}"#,
            #"{"ok":true,"state":"ok","semantic":{"canceled":true}}"#,
            #"{"ok":true,"state":"ok","semantic":{"note":"marks could not be read: open"}}"#,
            #"{"ok":true,"state":"ok","semantic_pre":{"note":"semantic matching not run: model"}}"#,
            #"{"ok":true,"state":"ok","digest_warning":"rank weights missing"}"#,
            #"{"ok":true,"state":"ok","explain":{"mode":"paused","note":"notes paused"}}"#,
            #"{"ok":true,"state":"ok","explain":{"mode":"off","note":"notes off"}}"#,
            #"{"ok":true,"state":"ok","advance":{"eligible":1,"limit":10,"attempted":1,"unread":0,"failed":0,"deferred":0,"fail_open":{"empty_description":1}}}"#,
            #"{"ok":true,"state":"ok","advance":{"eligible":1,"limit":10,"attempted":1,"unread":0,"failed":0,"deferred":0,"notes":{"unknown_relevance":1}}}"#,
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"pay_failed":2}}"#,
            // A listing that aged nothing because the clock read behind the ledger needs a look.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":5,"clock_behind":1}}"#,
            // Postings that died at the end of a mass hold: the owner should see them.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":0,"mass_dead":20}}"#,
            // A true mass absence by the share rule (6 of 20 open postings, a full listing),
            // dead after the 14-day hold: the same failure, with the item naming the board.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":14,"mass_dead":6,"items":[{"ats":"gh","token":"acme","outcome":"read","listed":14,"mass_dead":6,"dead":6}]}}"#,
            // Postings an unreadable-row listing held that then died (counted in mass_dead).
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":9,"mass_dead":1,"items":[{"ats":"wd","token":"a/B","outcome":"read","listed":9,"mass_dead":1,"unreadable_dead":1}]}}"#,
            // A clock behind within the window (the older guard) still fails.
            #"{"ok":true,"state":"ok","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":5,"clock_behind":1,"items":[{"ats":"gh","token":"x","outcome":"read","listed":5,"clock_behind":true}]}}"#,
        ]
        for json in failing {
            XCTAssertTrue(try decodeRun(json).hasFailures, json)
        }
    }

    /// The owner's work could not be read, so every digested job-board posting was kept: a check that did
    /// not run, which is a failure here as in `vani runs failures`, and the line says why. A store read in
    /// part by key, and postings waiting for their survivor, are not failures.
    func testNearDupOwnersWorkUnreadIsAFailure() throws {
        let why = "owner's work unreadable, no digested job-board posting demoted: labels"
        let run = try decodeRun(#"{"ok":true,"state":"ok","near_dup":{"compared":3,"worked_on_unread":"owner's work unreadable, no digested job-board posting demoted: labels"}}"#)
        XCTAssertEqual(run.nearDup?.workedOnUnread, why)
        XCTAssertTrue(run.nearDup?.isFailure ?? false)
        XCTAssertTrue(run.hasFailures)
        XCTAssertEqual(run.nearDup?.summary, why)
        let fine = try decodeRun(#"{"ok":true,"state":"ok","near_dup":{"compared":3,"worked_on_unread":"","worked_on_tolerated":"labels: 1 line(s) read by key","digested_board_waiting":2}}"#)
        XCTAssertFalse(fine.nearDup?.isFailure ?? true)
        XCTAssertFalse(fine.hasFailures)
        XCTAssertEqual(fine.nearDup?.summary, "finished (3 compared)")
    }

    /// An older vani sends none of the newer fields: still decodes, and a failed run still has failures.
    func testOlderVaniWithoutTheNewFieldsDecodesLeniently() throws {
        let old = try decodeRun(#"{"ok":true,"state":"failed","started_at":"2026-10-19T12:00:00Z","error":"x"}"#)
        XCTAssertTrue(old.hasFailures)
        XCTAssertNil(old.boards)
        XCTAssertNil(old.backendErrors)
        XCTAssertNil(old.trigger)
        XCTAssertNil(old.nearDup)
        XCTAssertNil(old.exclusions)
        XCTAssertNil(old.logos)
        XCTAssertNil(old.shadow)
        XCTAssertNil(old.semantic)
        XCTAssertNil(old.semanticPre)
        XCTAssertNil(old.explain)
        XCTAssertNil(old.digestWarning)
        XCTAssertEqual(old.logDropped, 0)
        let plain = try decodeRun(#"{"ok":true,"state":"ok","started_at":"2026-10-19T12:00:00Z"}"#)
        XCTAssertFalse(plain.hasFailures)
        let ran = try decodeRun(#"{"ok":true,"state":"ok","near_dup":{},"exclusions":{},"logos":{},"shadow":{}}"#)
        XCTAssertEqual(ran.nearDup?.summary, "finished (0 compared)")
        XCTAssertEqual(ran.exclusions?.summary, "finished")
        XCTAssertEqual(ran.logos?.summary, "0 fetched, 0 fresh")
        XCTAssertFalse(ran.hasFailures)
        XCTAssertFalse(ran.shadow?.isFailure ?? true)
    }

    // MARK: the board line

    func testBoardCopyLineIsAtsTokenCompanyError() {
        let item = PipelineStatus.LastRun.Boards.Item(ats: "eightfold", token: "microsoft", company: "Microsoft", outcome: .failed,
                                                      error: "list: http 429 (too many requests)")
        XCTAssertEqual(item.copyLine, "eightfold:microsoft (Microsoft): list: http 429 (too many requests)")
        XCTAssertEqual(PipelineStatus.LastRun.Boards.Item(ats: "wd", token: "t/External", company: "", outcome: .failed, error: "x").copyLine,
                       "wd:t/External: x")
        XCTAssertEqual(PipelineStatus.LastRun.Boards.Item(ats: "gh", token: "a", outcome: .failed).copyLine, "gh:a: none")
    }

    /// An error is untrusted text: one line, control characters gone, and past vani's
    /// own line bound it is cut, but the copy keeps more than the row shows.
    func testBoardCopyLineIsOneBoundedLineButLongerThanTheRow() {
        let messy = PipelineStatus.LastRun.Boards.Item(ats: "gh", token: "a", outcome: .failed, error: "first\nsecond\u{1B}[31m\t third \u{202E}")
        XCTAssertFalse(messy.copyLine.contains("\n"))
        XCTAssertFalse(messy.copyLine.contains("\u{1B}"))
        XCTAssertFalse(messy.copyLine.contains("\u{202E}"))
        XCTAssertTrue(messy.copyLine.hasPrefix("gh:a: first second"))

        let long = PipelineStatus.LastRun.Boards.Item(ats: "gh", token: "a", outcome: .failed, error: String(repeating: "e", count: 5000))
        XCTAssertLessThanOrEqual(long.copyLine.count, FailureReport.maxLine)
        let boards = PipelineStatus.LastRun.Boards(configured: 1, read: 0, failed: 1, listed: 0, items: [
            .init(ats: "gh", token: "a", outcome: .failed, error: String(repeating: "e", count: 400)),
        ])
        let line = boards.problems()[0]
        XCTAssertEqual(line.error.count, PipelineStatus.LastRun.Boards.maxError, "the row shows a bounded error")
        XCTAssertTrue(line.copyText.hasSuffix(String(repeating: "e", count: 400)), "Copy error copies the whole error")
    }

    // MARK: the reply

    func testReplyDecodesAndOlderOrNewerFieldsAreIgnored() throws {
        let r = try JobsClient.decoder.decode(FailureReport.self, from: Data(okReply.utf8))
        XCTAssertEqual(r.id, "20261022T090000.123Z-4242")
        XCTAssertTrue(r.hasFailures)
        XCTAssertEqual(r.cutLines, 0)
        XCTAssertEqual(r.shortenedLines, 0)
        XCTAssertTrue(r.text.contains("eightfold:microsoft (Microsoft)"))
        let cut = try JobsClient.decoder.decode(FailureReport.self, from: Data(#"{"version":1,"id":"i","has_failures":true,"text":"t","cut_lines":4,"shortened_lines":2,"future":{"a":1}}"#.utf8))
        XCTAssertEqual(cut.cutLines, 4)
        XCTAssertEqual(cut.shortenedLines, 2)
        XCTAssertThrowsError(try JobsClient.decoder.decode(FailureReport.self, from: Data(#"{"version":1,"id":"i","has_failures":true}"#.utf8)),
                             "a reply with no text is not a report")
    }

    // MARK: the call

    func testClientAsksForTheLatestRunsFailuresWithTheVaniPaths() throws {
        let vani = try fakeRunsVani(self, reply: okReply)
        let report = try PipelineClient(vaniBinary: vani, configPath: "/tmp/c.json", stateDir: "/tmp/state").failureReport()
        XCTAssertEqual(report.id, "20261022T090000.123Z-4242")
        XCTAssertTrue(report.text.hasSuffix("http 429\n"))
        let seen = try String(contentsOf: vani.deletingLastPathComponent().appendingPathComponent("calls.txt"), encoding: .utf8)
        XCTAssertEqual(seen, "runs failures --json|/tmp/state\n")
    }

    /// Nothing to copy is an error with a reason, never an empty copy.
    func testFailuresAreErrorsNotEmptyCopies() throws {
        func client(_ vani: URL, timeout: TimeInterval = 5) -> PipelineClient {
            PipelineClient(vaniBinary: vani, configPath: nil, stateDir: "/tmp/s", timeout: timeout)
        }
        // An older vani has no `runs`: exit 2, said as such.
        let old = try fakeRunsVani(self, reply: "", status: 2, body: #"[ "$1" = runs ] && { echo 'vani: unknown command "runs"' >&2; exit 2; }"#)
        XCTAssertThrowsError(try client(old).failureReport()) { err in
            XCTAssertTrue(String(describing: err).contains("cannot report failures"), "\(err)")
        }
        // vani's own refusal is passed on as it worded it.
        let refused = try fakeRunsVani(self, reply: #"{"error":"no run has been recorded yet"}"#, status: 1)
        XCTAssertThrowsError(try client(refused).failureReport()) { err in
            XCTAssertEqual(String(describing: err), "no run has been recorded yet")
        }
        // An empty report text.
        let empty = try fakeRunsVani(self, reply: #"{"version":1,"id":"i","has_failures":false,"text":""}"#)
        XCTAssertThrowsError(try client(empty).failureReport()) { err in
            XCTAssertTrue(String(describing: err).contains("empty failure report"), "\(err)")
        }
        // Not JSON at all.
        let junk = try fakeRunsVani(self, reply: "not json")
        XCTAssertThrowsError(try client(junk).failureReport())
        // A reply of another contract version is named as that.
        let newer = try fakeRunsVani(self, reply: #"{"version":2,"id":"i","has_failures":true,"text":"t"}"#)
        XCTAssertThrowsError(try client(newer).failureReport()) { err in
            XCTAssertTrue(String(describing: err).contains("version 2"), "\(err)")
        }
        // A vani that hangs is cut off at the timeout.
        let slow = try fakeRunsVani(self, reply: okReply, body: "sleep 30")
        let started = Date()
        XCTAssertThrowsError(try client(slow, timeout: 1).failureReport()) { err in
            XCTAssertTrue(String(describing: err).contains("did not finish within 1 s"), "\(err)")
        }
        XCTAssertLessThan(Date().timeIntervalSince(started), 10)
        // A binary that is not there.
        XCTAssertThrowsError(try client(URL(fileURLWithPath: "/nonexistent/vani")).failureReport())
    }

    // MARK: against the real vani

    private func realVani() throws -> URL {
        let vani = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().appendingPathComponent("build/vani")
        guard FileManager.default.isExecutableFile(atPath: vani.path) else {
            throw XCTSkip("no Go vani at \(vani.path); build it to run the contract test")
        }
        return vani
    }

    /// The failure report, the has_failures verdict and each board's line against the
    /// real `vani`: the app's button rule and per-board copy equal vani's, for runs of
    /// each shape, and the history `vani runs list` shows is what was written.
    func testButtonRuleAndBoardLinesAgreeWithTheRealVani() throws {
        let vani = try realVani()
        let state = try tempDir(self)
        let runs = state.appendingPathComponent("runs")
        try FileManager.default.createDirectory(at: runs, withIntermediateDirectories: true)
        let board = #"{"ats":"eightfold","token":"microsoft","company":"Microsoft","outcome":"failed","error":"list: http 429 (too many requests)"}"#
        let board2 = #"{"ats":"wd","token":"salesforce/External_Career_Site","company":"Salesforce","outcome":"failed","error":"list: page 41: workday pagination returned the same page twice"}"#
        let read = #"{"ats":"gh","token":"nvidia","company":"NVIDIA","outcome":"read","listed":3}"#
        func record(outcome: String, extra: String = "") -> String {
            #"{"v":1,"pid":1,"started_at":"2026-10-22T09:00:00.123Z","finished_at":"2026-10-22T09:04:00Z","outcome":"\#(outcome)"\#(extra)}"#
        }
        let cases: [(name: String, json: String)] = [
            ("clean", record(outcome: "ok", extra: #","boards":{"configured":1,"read":1,"failed":0,"skipped":0,"listed":3,"items":[\#(read)]}"#)),
            ("two failed boards", record(outcome: "ok", extra: #","boards":{"configured":3,"read":1,"failed":2,"skipped":0,"listed":3,"items":[\#(read),\#(board),\#(board2)]}"#)),
            ("rate-limited board", record(outcome: "ok", extra: #","boards":{"configured":2,"read":1,"failed":1,"rate_limited":1,"skipped":0,"listed":3,"items":[\#(read),{"ats":"ef","token":"microsoft.com","company":"Microsoft","outcome":"rate_limited","error":"rate limited by apply.careers.microsoft.com (HTTP 429), retry next run"}]}"#)),
            ("failed run", record(outcome: "failed", extra: #","stage":"pipeline","error":"pipeline: no decision backend read 20 postings in a row""#)),
            ("backend errors only", record(outcome: "ok", extra: #","backend_errors":{"causes":[{"backend":"openrouter","count":2,"example":"http 402"}],"unrecorded":1}"#)),
            ("cancelled", record(outcome: "cancelled")),
            ("cancelled with error", record(outcome: "cancelled", extra: #","stage":"pipeline","error":"context canceled""#)),
        ]
        let client = PipelineClient(vaniBinary: vani, configPath: state.appendingPathComponent("none.json").path, stateDir: state.path)
        for (name, json) in cases {
            try Data(json.utf8).write(to: runs.appendingPathComponent("last.json"))
            let status = try client.status()
            let report = try client.failureReport()
            XCTAssertEqual(report.hasFailures, status.lastRun.hasFailures, "\(name): the button rule differs from vani's has_failures")
            XCTAssertFalse(report.text.isEmpty, name)
            XCTAssertTrue(report.text.contains("Run record: \(runs.path)/last.json"), "\(name): the report names the run record\n\(report.text)")
            let lines = Set(report.text.split(separator: "\n").map(String.init))
            for item in status.lastRun.boards?.items.filter({ $0.outcome == .failed || $0.outcome == .rateLimited }) ?? [] {
                XCTAssertTrue(lines.contains(item.copyLine), "\(name): vani's report has no line equal to the row's copy\n\(item.copyLine)\n\(report.text)")
            }
            if !report.hasFailures { XCTAssertTrue(report.text.contains("No failures in this run."), name) }
        }
    }

    /// Run history through the real vani: finishing writes it, `runs list` shows it.
    func testRunsListAndFailuresByIDAgainstTheRealVani() throws {
        let vani = try realVani()
        let state = try tempDir(self)
        let history = state.appendingPathComponent("runs/history")
        try FileManager.default.createDirectory(at: history, withIntermediateDirectories: true)
        let id = "20261021T090000.000Z-77"
        let rec = #"{"v":1,"pid":77,"started_at":"2026-10-21T09:00:00Z","finished_at":"2026-10-21T09:01:00Z","outcome":"failed","stage":"pipeline","error":"older run failed"}"#
        try Data(rec.utf8).write(to: history.appendingPathComponent("\(id).json"))
        let env = VaniProcess.environment(configPath: state.appendingPathComponent("none.json").path, stateDir: state.path)
        let out = VaniProcess.run(vani, arguments: ["runs", "failures", "--json", id], environment: env, input: nil, timeout: 10, maxOutputBytes: 1 << 20)
        XCTAssertEqual(out.status, 0, String(decoding: out.stdout, as: UTF8.self))
        let report = try JobsClient.decoder.decode(FailureReport.self, from: out.stdout)
        XCTAssertEqual(report.id, id)
        XCTAssertTrue(report.hasFailures)
        XCTAssertTrue(report.text.contains("Error: older run failed"))
    }
}
