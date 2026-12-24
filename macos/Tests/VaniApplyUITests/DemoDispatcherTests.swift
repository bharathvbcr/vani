#if !MAC_APP_STORE
import AppKit
import SwiftUI
import XCTest
@testable import VaniApply
@testable import VaniApplyKit

@MainActor
final class DemoDispatcherTests: XCTestCase {
    private final class FakeApp: DemoDriving {
        var pane = "home"
        var ignoresPane = false
        var mainWindow: NSWindow?
        var studioWindow: NSWindow?
        var sheetDepth = 0
        var popoverShown = false
        var job: String?
        var busy = false
        var loading = false
        var dialogs = 0
        func setPane(_ id: String) { if !ignoresPane { pane = id } }
        func selectJob(_ which: DemoValue?) throws {
            if case let .string(s)? = which, s != "a" { throw DemoFailure(.badValue, "not listed") }
            job = "a"
        }
        var dialogAsked: Bool { dialogs > 0 }
        func clearDialogs() { dialogs -= 1; sheetDepth -= 1 }
        var quitWith: Int?
        func quit() { quitWith = sheetDepth }
    }

    private final class FakeCapture: DemoCapture {
        let backend = "fake"
        var isRecording = false
        var brokenOff: String?
        var started: [String] = []
        func start(window: NSWindow, to url: URL, fps: Int, hevc: Bool) async throws { started.append("\(url.lastPathComponent) \(fps) \(hevc)"); isRecording = true }
        var stopped: [String] = []
        func stop(partial: Bool, atLeast: Double) async throws -> DemoCaptureResult {
            isRecording = false
            stopped.append("\(partial) \(atLeast)")
            if let why = brokenOff { brokenOff = nil; throw DemoFailure(.recorder, why) }
            return DemoCaptureResult(url: URL(fileURLWithPath: "/o/a.mp4"), duration: 1.5, frames: 45, dropped: 0, width: 10, height: 20, backend: backend)
        }
        func snapshot(window: NSWindow, to url: URL) async throws -> (width: Int, height: Int, backend: String) { throw NSError(domain: "x", code: 1) }
    }

    private let app = FakeApp()
    private let registry = DemoRegistry()
    private let token = DemoRegistry.Token()
    private var root: URL!
    private var demo: DemoDispatcher!

    override func setUp() async throws {
        root = URL(fileURLWithPath: "/private/tmp/vani-demo-ui-\(UUID().uuidString.prefix(8))", isDirectory: true)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        demo = DemoDispatcher(registry: registry, driver: app, root: DemoRoot(url: root), capture: nil)
        demo.limits = .init(mount: 0.2, open: 0.2, load: 0.2, step: 0.2)
        for s in DemoCatalog.current.surfaces where s.kind == .pane { registry.mount(s.id, .surface(.init(isOpen: { true })), token) }
    }

    override func tearDown() async throws {
        demo.overlay.detach()
        try? FileManager.default.removeItem(at: root)
    }

    private func call(_ op: String, _ args: [String: DemoValue] = [:]) async -> Result<DemoValue, DemoFailure> { await demo.handle(DemoRequest(op: op, args: args)) }
    private func code(_ op: String, _ args: [String: DemoValue] = [:]) async -> DemoCode? { if case let .failure(f) = await call(op, args) { f.code } else { nil } }

    private func sheet(_ id: String, really: Bool = true, closes: Bool = true) -> () -> Bool {
        var open = false
        registry.mount(id, .surface(.init(isOpen: { open }, open: { [app] in open = true; if really { app.sheetDepth += 1 }; return true },
                                          close: { [app] in if closes { open = false; app.sheetDepth -= 1 } })), token)
        return { open }
    }

    func testBadCallsSayWhy() async {
        for (op, args, want) in [
            ("nope", [:], DemoCode.unknownOp), ("show", [:], .badRequest), ("show", ["surface": .number(1)], .badRequest),
            ("show", ["surface": .string("")], .badRequest), ("show", ["surface": .string("x")], .unknownSurface),
            ("show", ["surface": .string("home"), "extra": .null], .badRequest), ("show", ["surface": .string("home"), "job": .number(1)], .badValue),
            ("set", ["control": .string("x"), "value": .null], .badRequest), ("set", ["control": .string("x"), "value": .number(1)], .unknownControl),
            ("set", ["control": .string("jobs.query"), "value": .string("a")], .notAvailable), ("act", ["action": .string("x")], .unknownControl),
            ("select", ["job": .number(0)], .badRequest), ("select", ["job": .number(1.5)], .badRequest), ("select", ["job": .number(1)], .notAvailable),
            ("scroll", ["region": .string("home.tiles"), "to": .string("top")], .unknownControl), ("caption", ["text": .string("a"), "style": .string("b")], .badValue),
            ("caption", ["text": .string(String(repeating: "a", count: 281))], .badValue), ("caption", ["text": .string("a")], .notAvailable),
            ("spotlight", ["anchor": .string("x")], .unknownControl), ("window", ["width": .number(1), "height": .number(1)], .badValue),
            ("appearance", ["mode": .string("sepia")], .badValue), ("wait", ["until": .string("later")], .badValue),
            ("wait", ["until": .string("idle"), "timeout_ms": .number(-1)], .badValue), ("wait", ["until": .string("surface")], .badRequest),
            ("snapshot", ["name": .string("../x")], .io), ("snapshot", ["name": .string("x")], .recorder), ("record.start", ["name": .string("x")], .recorder),
            ("record.start", ["name": .string("x"), "fps": .number(0)], .badValue), ("record.stop", [:], .recorder), ("hello", ["a": .null], .badRequest),
        ] as [(String, [String: DemoValue], DemoCode)] {
            let got = await code(op, args)
            XCTAssertEqual(got, want, "\(op) \(args)")
        }
    }

    func testShowAnswersOnlyForWhatIsShown() async {
        let ok = await code("show", ["surface": .string("pipeline")])
        XCTAssertNil(ok)
        XCTAssertEqual(app.pane, "pipeline")
        app.ignoresPane = true
        let stuck = await code("show", ["surface": .string("jobs")])
        XCTAssertEqual(stuck, .timeout)
        app.ignoresPane = false
        let unwired = await code("show", ["surface": .string("answers.add")])
        XCTAssertEqual(unwired, .notAvailable)
        // Its binding turns true but no sheet ever comes up.
        _ = sheet("answers.add", really: false)
        let phantom = await code("show", ["surface": .string("answers.add")])
        XCTAssertEqual(phantom, .timeout)
        app.loading = true
        let loading = await code("show", ["surface": .string("home")])
        XCTAssertEqual(loading, .timeout)
    }

    /// However many of its waits run out one after another, an op answers within `total`: the client waits a little
    /// longer than that, and must hear the reason rather than give up on the connection.
    func testAnOpAnswersWithinTheTotalHoweverManyWaitsItHas() async {
        demo.limits = .init(mount: 30, open: 30, load: 30, step: 30, total: 0.4)
        app.loading = true
        let start = Date()
        let first = Task { await call("show", ["surface": .string("home")]) }
        let second = Task { await call("show", ["surface": .string("jobs")]) }
        let replies = [await first.value, await second.value]
        XCTAssertLessThan(Date().timeIntervalSince(start), 10)
        for r in replies {
            guard case let .failure(f) = r else { return XCTFail("\(r)") }
            XCTAssertEqual(f.code, .timeout)
        }
        XCTAssertFalse(app.pane == "jobs" && replies.contains { if case let .failure(f) = $0 { f.message.contains("turn") } else { false } },
                       "an op whose turn came too late was run")
        XCTAssertTrue(replies.contains { if case let .failure(f) = $0 { f.message.contains("turn") } else { false } }, "\(replies)")
    }

    /// A control that tidies what it was given has changed all the same.
    func testSetComparesTheTidiedValue() async {
        var held = "b"
        registry.mount("jobs", .surface(.init(isOpen: { true })), token)
        app.pane = "jobs"
        let tidy = { (s: String) in s.split(separator: ",").map { $0.trimmingCharacters(in: .whitespaces) }.sorted().joined(separator: ",") }
        registry.mount("jobs.filter.categories", .control(.init(get: { .string(held) }, set: { held = tidy($0.string ?? "") },
                                                           canonical: { v in v.string.map { .string(tidy($0)) } ?? v })), token)
        let ok = await code("set", ["control": .string("jobs.filter.categories"), "value": .string("z, a")])
        XCTAssertNil(ok)
        XCTAssertEqual(held, "a,z")
        // One that did not take the value is still told.
        registry.mount("jobs.filter.categories", .control(.init(get: { .string("stuck") }, set: { _ in })), token)
        let stuck = await code("set", ["control": .string("jobs.filter.categories"), "value": .string("a")])
        XCTAssertEqual(stuck, .timeout)
    }

    func testShowClosesWhatIsInTheWay() async {
        let add = sheet("answers.add"), draft = sheet("answers.draft")
        let first = await code("show", ["surface": .string("answers.add")])
        XCTAssertNil(first)
        let again = await code("show", ["surface": .string("answers.add")])
        XCTAssertNil(again)
        XCTAssertEqual(app.sheetDepth, 1, "one already open is left as it is")
        let second = await code("show", ["surface": .string("answers.draft")])
        XCTAssertNil(second)
        XCTAssertFalse(add())
        XCTAssertTrue(draft())
        let gone = await code("dismiss", ["surface": .string("answers.add")])
        XCTAssertEqual(gone, .notAvailable)
        let all = await call("dismiss")
        XCTAssertEqual(all, .success(.object(["closed": .array([.string("answers.draft")])])))
        XCTAssertEqual(app.sheetDepth, 0)
        let pane = await code("dismiss", ["surface": .string("answers")])
        XCTAssertEqual(pane, .badValue)
    }

    /// AppKit puts a quit off while a sheet is open, so everything is closed first, alerts included.
    func testQuitClosesEverythingFirst() async {
        let add = sheet("answers.add")
        _ = await call("show", ["surface": .string("answers.add")])
        app.dialogs = 2
        app.sheetDepth += 2
        let r = await code("quit")
        XCTAssertNil(r)
        XCTAssertFalse(add())
        XCTAssertEqual(app.quitWith, 0)
    }

    func testQuitStillHappensWhenASheetWillNotClose() async {
        _ = sheet("answers.add", closes: false)
        _ = await call("show", ["surface": .string("answers.add")])
        let r = await code("quit")
        XCTAssertNil(r)
        XCTAssertEqual(app.quitWith, 1)
    }

    /// An alert still on its way in is waited for, never closed half way.
    func testAnAlertOnItsWayInIsWaitedFor() async {
        app.dialogs = 1
        let early = await code("show", ["surface": .string("answers")])
        XCTAssertEqual(early, .timeout)
        XCTAssertEqual(app.dialogs, 1, "not told to close before it is up")
        app.sheetDepth = 1
        let up = await code("show", ["surface": .string("answers")])
        XCTAssertNil(up)
        XCTAssertEqual(app.dialogs, 0)
    }

    func testASheetThatWillNotCloseIsATimeout() async {
        _ = sheet("answers.add", closes: false)
        _ = await call("show", ["surface": .string("answers.add")])
        let r = await code("dismiss")
        XCTAssertEqual(r, .timeout)
    }

    func testSetReadsBack() async {
        app.pane = "jobs"
        var query = "", seen: [String] = []
        registry.mount("jobs.query", .control(.text(Binding(get: { query }, set: { query = $0; seen.append($0) }))), token)
        let typed = await code("set", ["control": .string("jobs.query"), "value": .string("rust"), "typing_ms": .number(200)])
        XCTAssertNil(typed)
        XCTAssertEqual(query, "rust")
        XCTAssertEqual(seen, ["r", "ru", "rus", "rust"])
        // A model that refuses the change without saying so.
        registry.mount("jobs.query", .control(.text(.constant(""))), token)
        let ignored = await code("set", ["control": .string("jobs.query"), "value": .string("x")])
        XCTAssertEqual(ignored, .timeout)
        registry.mount("jobs.insights.shown", .control(.toggle(.constant(false))), token)
        let wrong = await code("set", ["control": .string("jobs.insights.shown"), "value": .string("yes")])
        XCTAssertEqual(wrong, .badValue)
        let typing = await code("set", ["control": .string("jobs.insights.shown"), "value": .bool(true), "typing_ms": .number(100)])
        XCTAssertEqual(typing, .badValue)
        app.pane = "home"
        let hidden = await code("set", ["control": .string("jobs.query"), "value": .string("x")])
        XCTAssertEqual(hidden, .notAvailable, "a control off screen is never set")
    }

    func testWaitDoesNotBlockTheQueueAndQueuedOpsKeepOrder() async {
        app.busy = true
        let waiting = Task { await call("wait", ["until": .string("idle"), "timeout_ms": .number(5000)]) }
        try? await Task.sleep(for: .milliseconds(50))
        let one = Task { await call("show", ["surface": .string("jobs")]) }, two = Task { await call("show", ["surface": .string("audit")]) }
        _ = await call("state")
        _ = await (one.value, two.value)
        XCTAssertEqual(app.pane, "audit", "the later one ran last")
        app.busy = false
        let r = await waiting.value
        XCTAssertEqual(r, .success(.object([:])))
        app.busy = true
        let late = await code("wait", ["until": .string("idle"), "timeout_ms": .number(60)])
        XCTAssertEqual(late, .timeout)
    }

    func testCatalogSaysWhatIsMounted() async throws {
        guard case let .success(.object(o)) = await call("catalog"), case let .array(list)? = o["surfaces"] else { return XCTFail("catalog") }
        XCTAssertEqual(list.count, DemoCatalog.current.surfaces.count)
        func mounted(_ id: String) -> Bool? { for case let .object(e) in list where e["id"]?.string == id { return e["mounted"]?.bool }; return nil }
        XCTAssertEqual(mounted("home"), true)
        XCTAssertEqual(mounted("jobs"), false, "registered, but not the pane shown")
        XCTAssertEqual(mounted("answers.add"), false)
        XCTAssertNotNil(o["controls"]); XCTAssertNotNil(o["actions"]); XCTAssertNotNil(o["anchors"])
    }

    func testRecorderOps() async {
        let cap = FakeCapture()
        demo = DemoDispatcher(registry: registry, driver: app, root: DemoRoot(url: root), capture: cap)
        let noWindow = await code("record.start", ["name": .string("take")])
        XCTAssertEqual(noWindow, .notAvailable)
        app.mainWindow = window()
        let idle = await code("record.stop")
        XCTAssertEqual(idle, .notAvailable)
        _ = await call("record.start", ["name": .string("take"), "codec": .string("hevc")])
        XCTAssertEqual(cap.started, ["take.mp4 30 true"])
        let twice = await code("record.start", ["name": .string("b")]), quit = await code("quit")
        XCTAssertEqual(twice, .busy)
        XCTAssertEqual(quit, .busy)
        for bad in [["partial": DemoValue.number(1)], ["at_least_s": .number(-1)], ["at_least_s": .number(3601)], ["at_least_s": .string("1")], ["more": .bool(true)]] {
            guard case let .failure(f) = await call("record.stop", bad) else { return XCTFail("\(bad)") }
            XCTAssertTrue([.badValue, .badRequest].contains(f.code), "\(bad): \(f)")
        }
        XCTAssertTrue(cap.isRecording, "a refused stop stops nothing")
        guard case let .success(.object(o)) = await call("record.stop", ["partial": .bool(true), "at_least_s": .number(1.25)]) else { return XCTFail("stop") }
        XCTAssertEqual(cap.stopped, ["true 1.25"])
        XCTAssertEqual(o["frames"], .number(45)); XCTAssertEqual(o["duration_s"], .number(1.5))
        let failed = await code("snapshot", ["name": .string("a")])
        XCTAssertEqual(failed, .recorder)
    }

    /// A recording that broke off is told by the status, by the next step, and by record.stop, and then it is over.
    func testARecordingThatBrokeOffIsToldAtOnce() async {
        let cap = FakeCapture()
        demo = DemoDispatcher(registry: registry, driver: app, root: DemoRoot(url: root), capture: cap)
        app.mainWindow = window()
        _ = await call("record.start", ["name": .string("take")])
        (cap.isRecording, cap.brokenOff) = (false, "blank from 12.6 s on")
        guard case let .success(.object(o)) = await call("record.status") else { return XCTFail("status") }
        XCTAssertEqual(o["failure"], .string("blank from 12.6 s on")); XCTAssertEqual(o["recording"], .bool(false))
        guard case let .failure(f) = await call("clear") else { return XCTFail("the next step went on") }
        XCTAssertEqual(f.code, .recorder); XCTAssertEqual(f.message, "blank from 12.6 s on")
        let after = await code("clear"), stop = await call("record.stop"), again = await code("record.stop")
        XCTAssertNil(after)
        guard case let .failure(s) = stop else { return XCTFail("stop called it a good take") }
        XCTAssertEqual(s.message, "blank from 12.6 s on")
        XCTAssertEqual(again, .notAvailable)
    }

    private func window() -> NSWindow {
        let w = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 700, height: 500), styleMask: [.titled], backing: .buffered, defer: false)
        w.isReleasedWhenClosed = false
        return w
    }

    /// The overlay must be over the window and out of everyone's way: no clicks, no key, nothing for VoiceOver.
    func testOverlay() async throws {
        let w = window()
        app.mainWindow = w
        let r = await code("caption", ["text": .string("Hi"), "duration_ms": .number(400)])
        XCTAssertNil(r)
        let panel = try XCTUnwrap(demo.overlay.window)
        XCTAssertTrue(panel.parent === w)
        XCTAssertEqual(panel.frame, w.frame)
        XCTAssertTrue(panel.ignoresMouseEvents)
        XCTAssertFalse(panel.canBecomeKey || panel.canBecomeMain)
        XCTAssertTrue(panel.isAccessibilityHidden())
        XCTAssertEqual(demo.overlay.local(NSRect(x: w.frame.minX + 10, y: w.frame.maxY - 30, width: 5, height: 20)), CGRect(x: 10, y: 10, width: 5, height: 20))
        XCTAssertEqual(demo.overlay.model.caption, .init(text: "Hi", title: false))
        try await Task.sleep(for: .milliseconds(500))
        XCTAssertNil(demo.overlay.model.caption, "it leaves by itself")
        demo.overlay.model.pointer = .zero
        _ = await call("clear")
        XCTAssertNil(demo.overlay.model.pointer)
    }

    // MARK: seams

    private enum Mode: String, CaseIterable { case bars, dots }
    @Observable final class Box { var on = false; var text = ""; var n = 2; var item: String? }
    private struct Probe: View {
        @Bindable var box: Box
        @State private var mode = Mode.bars
        var body: some View {
            ScrollView {
                VStack {
                    Text(box.text).demoAnchor("t.top")
                    Color.clear.frame(height: 3000)
                    Text("end").demoAnchor("t.end")
                }
            }
            .demoRegion("t.region")
            .demoSurface("t.sheet", isPresented: $box.on).demoSurface("t.item", item: $box.item) { box.text.isEmpty ? nil : box.text }
            .demoChoice("t.mode", $mode).demoText("t.text", $box.text).demoNumber("t.n", $box.n, in: 1...5).demoToggle("t.on", $box.on)
            .demoAction("t.act") { box.n = 5 }
        }
    }

    private func host(_ v: some View) async throws -> NSWindow {
        let w = window()
        w.contentView = NSHostingView(rootView: v)
        w.contentView?.layoutSubtreeIfNeeded()
        try await Task.sleep(for: .milliseconds(150))
        return w
    }

    func testModifiersMountAndDrive() async throws {
        let reg = DemoRegistry(), box = Box()
        DemoRegistry.current = reg
        defer { DemoRegistry.current = nil }
        let w = try await host(Probe(box: box))
        defer { w.contentView = nil }
        XCTAssertEqual(reg.mountedIDs, ["t.top", "t.end", "t.region", "t.sheet", "t.item", "t.mode", "t.text", "t.n", "t.on", "t.act"])
        let item = try XCTUnwrap(reg.surface("t.item"))
        XCTAssertEqual(try item.open?(), false, "nothing to open it with")
        try reg.control("t.text")?.set(.string("x"))
        XCTAssertEqual(try reg.surface("t.item")?.open?(), true)
        XCTAssertEqual(box.item, "x")
        for (id, bad) in [("t.n", DemoValue.number(6)), ("t.n", .number(1.5)), ("t.n", .string("2")), ("t.mode", .string("pie")), ("t.on", .number(1)), ("t.text", .null)] {
            XCTAssertThrowsError(try XCTUnwrap(reg.control(id)).set(bad), id) { XCTAssertEqual(($0 as? DemoFailure)?.code, .badValue) }
        }
        try reg.control("t.mode")?.set(.string("dots"))
        try reg.action("t.act")?()
        XCTAssertEqual(box.n, 5)
        let region = try XCTUnwrap(reg.anchor("t.region")?.regionScrollView)
        let s = DemoScroller(region)
        XCTAssertEqual(s.fraction, 0)
        s.set(fraction: 1)
        XCTAssertEqual(s.fraction, 1, accuracy: 0.001)
        s.move(to: s.origin(showing: try XCTUnwrap(reg.anchor("t.top"))))
        XCTAssertEqual(s.fraction, 0, accuracy: 0.01)
        w.contentView = NSHostingView(rootView: Text("gone"))
        try await Task.sleep(for: .milliseconds(150))
        XCTAssertEqual(reg.mountedIDs, [], "a view that left takes its entries with it")
    }

    @MainActor private final class Rows {
        var closures = 0
        func built(wired: Bool, _ n: Int, _ test: DemoDispatcherTests) async throws -> Int {
            closures = 0
            let w = try await test.host(RowList(rows: self, n: n, wired: wired))
            defer { w.contentView = nil }
            return closures
        }
    }

    private struct RowList: View {
        let rows: Rows, n: Int, wired: Bool
        @State private var picked: Set<Int> = []
        var body: some View {
            if wired {
                List(0..<n, id: \.self, selection: $picked) { i in
                    let _ = rows.closures += 1
                    Text("Row \(i)").demoAnchor("t.row").demoAction("t.act") {}.demoSurface("t.surface").demoToggle("t.on", .constant(true)).tag(i)
                }
            } else {
                List(0..<n, id: \.self, selection: $picked) { i in
                    let _ = rows.closures += 1
                    Text("Row \(i)").tag(i)
                }
            }
        }
    }

    /// The seam is in every row of the Jobs list as shipped. A row of conditional content is built only to be counted,
    /// which made the 5,000-row list build them all.
    func testAListRowIsNotBuiltToBeCounted() async throws {
        XCTAssertNil(DemoRegistry.current)
        let rows = Rows()
        let plain = try await rows.built(wired: false, 3000, self), wired = try await rows.built(wired: true, 3000, self)
        XCTAssertGreaterThan(plain, 0, "the list drew nothing, so this measured nothing")
        XCTAssertLessThan(plain, 3000, "a plain list builds every row here, so this measured nothing")
        XCTAssertLessThanOrEqual(wired, plain + 50)
        for v in [String(reflecting: type(of: Text("x").demoAnchor("a"))), String(reflecting: type(of: Text("x").demoRegion("a"))),
                  String(reflecting: type(of: Text("x").demoSurface("a"))), String(reflecting: type(of: Text("x").demoAction("a") {})),
                  String(reflecting: type(of: Text("x").demoSurface("a", isPresented: .constant(true)))),
                  String(reflecting: type(of: Text("x").demoText("a", .constant("")))), String(reflecting: type(of: Text("x").demoNumber("a", .constant(1))))] {
            XCTAssertFalse(v.hasPrefix("SwiftUI._ConditionalContent"), v)
        }
    }

    /// As shipped the modifiers put nothing on screen.
    func testModifiersAddNothingOutsideADemo() async throws {
        XCTAssertNil(DemoRegistry.current)
        let w = try await host(Probe(box: Box()))
        defer { w.contentView = nil }
        func probes(_ v: NSView) -> Int { (v is DemoProbeView ? 1 : 0) + v.subviews.reduce(0) { $0 + probes($1) } }
        XCTAssertEqual(probes(try XCTUnwrap(w.contentView)), 0)
    }

    private struct Gated: View {
        @Bindable var box: Box
        var body: some View {
            Text("x").demoAction("t.gated", enabled: box.on) { box.n += 1 }
        }
    }

    /// A button that is disabled cannot be pressed by a demo either.
    func testADisabledButtonsActionIsNotAvailable() async throws {
        let reg = DemoRegistry(), box = Box()
        DemoRegistry.current = reg
        defer { DemoRegistry.current = nil }
        let w = try await host(Gated(box: box))
        defer { w.contentView = nil }
        XCTAssertNil(reg.action("t.gated"))
        box.on = true
        try await Task.sleep(for: .milliseconds(150))
        let before = box.n
        try reg.action("t.gated")?()
        XCTAssertEqual(box.n, before + 1)
        box.on = false
        try await Task.sleep(for: .milliseconds(150))
        XCTAssertNil(reg.action("t.gated"), "disabled again")

        registry.mount("home.refresh", .action(nil), token)
        let refused = await code("act", ["action": .string("home.refresh")])
        XCTAssertEqual(refused, .notAvailable)
    }

    func testExclusionsControlRefusesWhatTheFieldWould() async throws {
        let reply = #"{"exclude":{"titles":["intern"],"title_unless":[],"companies":[],"locations":[],"only_locations":[],"descriptions":[]},"max_entries":2,"max_descriptions":1,"max_entry_bytes":10}"#
        let vani = root.appendingPathComponent("vani")
        try Data("#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '\(reply)'\n".utf8).write(to: vani)
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: vani.path)

        let down = ExclusionsEditor(client: { ExclusionsClient(vaniBinary: URL(fileURLWithPath: "/nonexistent/vani")) })
        await down.load()
        XCTAssertThrowsError(try DemoWiring.exclusions(down, \.titles).set(.string("x"))) { XCTAssertEqual(($0 as? DemoFailure)?.code, .notAvailable) }

        let editor = ExclusionsEditor(client: { ExclusionsClient(vaniBinary: vani) })
        await editor.load()
        let titles = DemoWiring.exclusions(editor, \.titles)
        XCTAssertEqual(titles.get(), .string("intern"))
        for bad in [DemoValue.number(1), .null, .string("a\nb\nc"), .string(String(repeating: "x", count: 11)), .string(String(repeating: "y", count: 100_000))] {
            XCTAssertThrowsError(try titles.set(bad)) { XCTAssertEqual(($0 as? DemoFailure)?.code, .badValue) }
            XCTAssertEqual(editor.lists.titles, ["intern"], "a refusal changes nothing")
        }
        XCTAssertThrowsError(try titles.set(.string("senior\nsenior")), "a line given twice") { XCTAssertEqual(($0 as? DemoFailure)?.code, .badValue) }
        for given in ["senior\n", "  senior \n\n"] {
            try titles.set(.string(given))
            XCTAssertEqual(editor.lists.titles, ["senior"])
            XCTAssertEqual(titles.canonical?(.string(given)), titles.get(), "what set waits to read back")
        }
        XCTAssertEqual(titles.canonical?(.number(1)), .number(1), "a bad value is left for set to refuse")
        try titles.set(.string(""))
        XCTAssertEqual(editor.lists.titles, [])
    }

    /// A closed Studio keeps its views: only the window on screen is the Studio, whichever opened last or sorts first.
    func testTheStudioShownIsTheOneOnScreen() {
        let reg = DemoRegistry(), tokens = [DemoRegistry.Token(), DemoRegistry.Token()]
        let windows = [window(), window()], probes = [DemoProbeView(), DemoProbeView()]
        for (i, key) in ["a", "b"].enumerated() {
            windows[i].contentView?.addSubview(probes[i])
            reg.mount("studio.editor:" + key, .anchor(probes[i]), tokens[i])
        }
        XCTAssertNil(DemoWiring.shownStudio(["a", "b"], selected: "a", in: reg), "nothing on screen")
        windows[1].orderFrontRegardless()
        defer { windows.forEach { $0.orderOut(nil) } }
        XCTAssertEqual(DemoWiring.shownStudio(["a", "b"], selected: "a", in: reg)?.key, "b")
        windows[0].orderFrontRegardless()
        XCTAssertEqual(DemoWiring.shownStudio(["a", "b"], selected: "b", in: reg)?.key, "b")
        XCTAssertEqual(DemoWiring.shownStudio(["a", "b"], selected: nil, in: reg)?.key, "a")
        XCTAssertNil(DemoWiring.shownStudio([], selected: "a", in: reg))
    }

    /// A caption must not cover what it is about.
    func testACaptionLeavesTheSpotlightClear() {
        let at = { (y: CGFloat, h: CGFloat) in DemoOverlayView.captionAtTop(spotlight: CGRect(x: 100, y: y, width: 300, height: h), height: 820) }
        XCTAssertFalse(DemoOverlayView.captionAtTop(spotlight: nil, height: 820))
        XCTAssertFalse(at(200, 100), "clear of the bottom")
        XCTAssertTrue(at(740, 30), "buttons at the bottom")
        XCTAssertTrue(at(140, 600), "a tall one that ends where captions go")
        XCTAssertFalse(at(60, 740), "no room at either end")
    }

    /// A Form gives a group's anchor to each of its rows, and the place is all of them; rows of a list stay apart.
    func testAGroupIsOnePlace() throws {
        let reg = DemoRegistry(), w = window()
        w.orderFrontRegardless()
        defer { w.orderOut(nil) }
        for (id, group) in [("group", true), ("row", false)] {
            let probes = [100, 200].map { DemoProbeView(frame: NSRect(x: 20, y: $0, width: 300, height: 40)) }
            // Held to the end: a token that is gone can share its identity with the next one made.
            let tokens = probes.map { _ in DemoRegistry.Token() }
            for (p, token) in zip(probes, tokens) {
                p.id = id
                p.group = group
                w.contentView?.addSubview(p)
                reg.mount(id, .anchor(p), token)
            }
            let place = try XCTUnwrap(reg.place(XCTUnwrap(reg.anchor(id))))
            XCTAssertEqual(place.height, group ? 140 : 40, id)
            tokens.forEach(reg.unmount)
        }
    }

    func testAnOldViewLeavingKeepsItsReplacement() throws {
        let reg = DemoRegistry(), a = DemoRegistry.Token(), b = DemoRegistry.Token()
        var ran = ""
        reg.mount("x", .action { ran = "a" }, a)
        reg.mount("x", .action { ran = "b" }, b)
        reg.unmount(a)
        try reg.action("x")?()
        XCTAssertEqual(ran, "b")
        reg.update("x", .action { ran = "late" }, a)
        try reg.action("x")?()
        XCTAssertEqual(ran, "b", "a view that left does not come back")
        reg.unmount(b)
        XCTAssertNil(reg.action("x"))
    }
}
#endif
