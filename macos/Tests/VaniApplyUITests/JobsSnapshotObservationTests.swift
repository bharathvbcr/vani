import Foundation
import Observation
import XCTest
@testable import VaniApply
import VaniApplyKit

/// Verifies `JobsModel`'s split `@Observable` state (`pageState`, `selectionState`, `searchState`,
/// `detailState`) and `IndexedJobsPage` snapshot lifecycle:
/// - `refresh()` populates `pageState.snapshot` consistently with `page`.
/// - `applyWrite` patches `pageState.snapshot` consistently with `JobsPage.patched`.
/// - High-frequency mutations to selection, search query, note drafts, and detail feedback do NOT
///   invalidate observers of `pageState.snapshot`.
@MainActor
final class JobsSnapshotObservationTests: XCTestCase {
    private func model(_ f: JobsFixture) -> JobsModel {
        let vani = f.dir.appendingPathComponent("vani")
        let m = JobsModel { JobsClient(vaniBinary: vani, timeout: 10) }
        m.reconcileDelay = 5
        return m
    }

    /// Runs `mutate` while observing `read`; returns `true` iff `Observation.withObservationTracking`
    /// fired `onChange`.
    private func didInvalidate<T>(_ read: () -> T, during mutate: () -> Void) -> Bool {
        var fired = false
        _ = withObservationTracking(read) {
            fired = true
        }
        mutate()
        return fired
    }

    func testRefreshPopulatesSnapshotConsistentlyWithPage() async throws {
        let f = try JobsFixture(self)
        let m = model(f)
        XCTAssertNil(m.pageState.snapshot)
        await m.refresh()

        let snap = try XCTUnwrap(m.pageState.snapshot)
        let page = try XCTUnwrap(m.page)
        XCTAssertEqual(snap, IndexedJobsPage(page))
        XCTAssertEqual(snap.keys, JobsFixture.standardOrder)
        for j in page.jobs {
            XCTAssertEqual(m.pageState.job(for: j.key), j)
        }
    }

    func testWritePatchesSnapshotConsistentlyWithoutRelisting() async throws {
        let f = try JobsFixture(self)
        let m = model(f)
        await m.refresh()
        let beforePage = try XCTUnwrap(m.page)
        let key = JobsFixture.roles[1].key
        try f.setWriteReply(key, mark: "hidden")

        let invalidated = didInvalidate({ m.pageState.snapshot?.keys }) {
            // Baseline check: reading snapshot does not fire before mutation.
        }
        XCTAssertFalse(invalidated)

        var snapshotChanged = false
        _ = withObservationTracking({ m.pageState.snapshot?.keys }) {
            snapshotChanged = true
        }
        await m.setMark(key, .hidden)

        XCTAssertTrue(snapshotChanged, "a write that patches the page must notify snapshot observers")
        let snap = try XCTUnwrap(m.pageState.snapshot)
        let expectedPage = try XCTUnwrap(beforePage.patched(with: {
            var j = JobsFixture.roles[1]
            j.mark = .hidden
            return j
        }(), minRelevance: m.filter.minRelevance))
        XCTAssertEqual(snap, IndexedJobsPage(expectedPage))
        XCTAssertNil(m.pageState.job(for: key))
    }

    func testSelectionQueryNoteDraftAndDetailMutationsDoNotInvalidatePageSnapshot() async throws {
        let f = try JobsFixture(self)
        let m = model(f)
        await m.refresh()
        let initialSnapshot = try XCTUnwrap(m.pageState.snapshot)
        let first = JobsFixture.roles[0].key
        let second = JobsFixture.roles[1].key

        // Selection changes must not invalidate pageState.snapshot.
        let selectionHitSnapshot = didInvalidate({ m.pageState.snapshot }) {
            m.selection = first
            m.selection = second
            m.selectedKeys = [first, second]
            m.selection = first
        }
        XCTAssertFalse(selectionHitSnapshot, "selection changes must not notify pageState.snapshot observers")

        // Search query typing must not invalidate pageState.snapshot synchronously.
        let queryHitSnapshot = didInvalidate({ m.pageState.snapshot }) {
            m.query = "eng"
            m.query = "engineer"
        }
        XCTAssertFalse(queryHitSnapshot, "typing in the search field must not notify pageState.snapshot observers")

        // Typing into a note draft must not invalidate pageState.snapshot or selectionState.
        let noteHitSnapshot = didInvalidate({ m.pageState.snapshot }) {
            m.editNote(first, "draft line 1")
            m.editNote(first, "draft line 1\ndraft line 2")
        }
        XCTAssertFalse(noteHitSnapshot, "note draft typing must not notify pageState.snapshot observers")

        let noteHitSelection = didInvalidate({ m.selectionState.selection }) {
            m.editNote(first, "draft line 3")
        }
        XCTAssertFalse(noteHitSelection, "note draft typing must not notify selectionState observers")

        // Detail state mutations (e.g., wouldApply / loadingDetail) must not invalidate pageState.snapshot.
        let detailHitSnapshot = didInvalidate({ m.pageState.snapshot }) {
            m.detailState.wouldApply[first] = true
            m.detailState.loadingDetail = true
            m.detailState.loadingDetail = false
        }
        XCTAssertFalse(detailHitSnapshot, "detailState mutations must not notify pageState.snapshot observers")

        // Selection changes must not invalidate detailState.noteDrafts.
        let selectionHitNoteDrafts = didInvalidate({ m.detailState.noteDrafts }) {
            m.selection = second
        }
        XCTAssertFalse(selectionHitNoteDrafts, "selection changes must not notify noteDrafts observers")

        // The snapshot itself is still untouched by all of the above.
        XCTAssertEqual(m.pageState.snapshot, initialSnapshot)
    }
}
