import XCTest
@testable import VaniApplyKit

final class DemoCatalogTests: XCTestCase {
    private var repo: URL {
        URL(fileURLWithPath: #filePath).deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    }

    func testTheSwiftCatalogIsTheGoTools() throws {
        let json = try JSONDecoder().decode(DemoCatalog.self, from: Data(contentsOf: repo.appendingPathComponent("cmd/vani-demo/catalog.json")))
        let mine = DemoCatalog.current
        XCTAssertEqual(json.version, mine.version)
        func same<T: Equatable>(_ a: [T], _ b: [T], _ what: String) {
            for (x, y) in zip(a, b) where x != y { XCTFail("\(what): catalog.json has \(x), Swift has \(y)") }
            XCTAssertEqual(a.count, b.count, what)
        }
        same(json.surfaces, mine.surfaces, "surfaces")
        same(json.controls, mine.controls, "controls")
        same(json.actions, mine.actions, "actions")
        same(json.anchors, mine.anchors, "anchors")
    }

    func testIdsAreUniqueAndPointAtSurfaces() {
        let c = DemoCatalog.current
        XCTAssertFalse(c.surfaces.isEmpty || c.controls.isEmpty || c.actions.isEmpty || c.anchors.isEmpty)
        for ids in [c.surfaces.map(\.id), c.controls.map(\.id), c.actions.map(\.id), c.anchors.map(\.id)] {
            XCTAssertEqual(ids.count, Set(ids).count, "\(Dictionary(grouping: ids) { $0 }.filter { $1.count > 1 }.keys)")
            for id in ids { XCTAssertNotNil(id.range(of: "^[a-z0-9_]+(\\.[a-z0-9_]+)*$", options: .regularExpression), id) }
        }
        for s in c.surfaces {
            XCTAssertEqual(s.kind == .pane, s.parent == nil && s.kind != .sheet && s.kind != .window, s.id)
            if let p = s.parent { XCTAssertNotNil(c.surface(p), s.id) }
            XCTAssertEqual(c.path(to: s.id).last, s)
            if s.kind == .section { XCTAssertNotNil(c.anchor(s.id), "a section is found by its anchor: \(s.id)") }
        }
        for (id, s) in c.controls.map({ ($0.id, $0.surface) }) + c.actions.map({ ($0.id, $0.surface) }) + c.anchors.map({ ($0.id, $0.surface) }) {
            XCTAssertNotNil(c.surface(s), id)
        }
    }
}
