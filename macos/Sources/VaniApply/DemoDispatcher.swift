#if !MAC_APP_STORE
import AppKit
import VaniApplyKit

/// What the dispatcher asks of the app. `DemoWiring` answers it from the real models and windows.
@MainActor
protocol DemoDriving: AnyObject {
    /// The pane shown, as its catalog id.
    var pane: String { get }
    func setPane(_ id: String)
    var mainWindow: NSWindow? { get }
    /// The open Resume Studio window.
    var studioWindow: NSWindow? { get }
    /// Sheets and dialogs stacked on the main window or the Studio's.
    var sheetDepth: Int { get }
    var popoverShown: Bool { get }
    /// The open posting's key.
    var job: String? { get }
    /// Opens a posting by key or 1-based place in the list; nil keeps the open one, else takes the first.
    func selectJob(_ which: DemoValue?) throws
    /// Work is running that a viewer would see end.
    var busy: Bool { get }
    /// The shown pane is still reading its data.
    var loading: Bool { get }
    /// A dialog the catalog does not name (an alert, a confirmation) is up or on its way.
    var dialogAsked: Bool { get }
    /// Closes the one showing.
    func clearDialogs()
    /// Ends the app for certain, soon after the call returns.
    func quit()
}

/// When the op being run has to have answered; nil outside one.
enum DemoDeadline { @TaskLocal static var end: Date? }

/// Runs one control request at a time on the main actor and answers only once the app shows the result.
@MainActor
final class DemoDispatcher {
    /// How long a surface, a control or a list gets to reach the asked state.
    struct Limits {
        var mount = 5.0
        var open = 20.0
        var load = 20.0
        var step = 8.0
        /// All of them together: one `show` goes through several. The client waits longer than this (appOpLimit in
        /// cmd/vani-demo/ops.go), so that it is told why and keeps its connection.
        var total = 45.0
    }

    let registry: DemoRegistry
    let driver: DemoDriving
    let overlay: DemoOverlay
    let capture: DemoCapture?
    let root: DemoRoot
    var catalog = DemoCatalog.current
    var limits = Limits()
    private var turn: Task<Void, Never>?
    /// Whether a caller was told that the recording broke off.
    private var toldBroken = false
    /// Ops that go on after that: they only read, or they are how a caller gets past it.
    private static let past: Set<String> = ["hello", "catalog", "state", "record.status", "record.start", "record.stop", "quit"]

    init(registry: DemoRegistry, driver: DemoDriving, root: DemoRoot, overlay: DemoOverlay = DemoOverlay(), capture: DemoCapture? = DemoCaptures.make()) {
        self.registry = registry
        self.driver = driver
        self.root = root
        self.overlay = overlay
        self.capture = capture
    }

    /// Ops that only read, or that must get through while another waits, run beside the queue.
    private static let unqueued: Set<String> = ["hello", "catalog", "state", "wait", "record.status"]

    func handle(_ request: DemoRequest) async -> Result<DemoValue, DemoFailure> {
        // Counted from here, where the client's own clock starts, so an op that waits its turn is not given longer.
        await DemoDeadline.$end.withValue(deadline(request)) { await handleInTime(request) }
    }

    /// When the op has to have answered. `wait` has a limit of its own, and closing a recording takes what it takes.
    private func deadline(_ request: DemoRequest) -> Date? {
        guard request.op != "wait", !request.op.hasPrefix("record.") else { return nil }
        // Typing and scrolling take as long as they were asked to. A caption's duration runs after the reply.
        let asked = ["typing_ms", request.op == "scroll" ? "duration_ms" : ""].compactMap { request.args[$0]?.number }.reduce(0, +)
        return Date().addingTimeInterval(limits.total + min(max(asked, 0), 60_000) / 1000)
    }

    private func handleInTime(_ request: DemoRequest) async -> Result<DemoValue, DemoFailure> {
        if Self.unqueued.contains(request.op) { return await run(request) }
        // Clients share one window, so what changes it is done one at a time in arrival order.
        let before = turn
        let mine = Task { () -> Result<DemoValue, DemoFailure> in
            await before?.value
            // Its client has given up on it, and what it would change now belongs to the next one.
            if let end = DemoDeadline.end, Date() >= end { return .failure(DemoFailure(.timeout, "\(request.op) did not get its turn in time")) }
            return await run(request)
        }
        turn = Task { _ = await mine.value }
        return await withTaskCancellationHandler { await mine.value } onCancel: { mine.cancel() }
    }

    private func run(_ request: DemoRequest) async -> Result<DemoValue, DemoFailure> {
        do { return .success(.object(try await perform(request.op, DemoArgs(request.args)))) } catch let f as DemoFailure {
            return .failure(f)
        } catch is CancellationError {
            return .failure(DemoFailure(.timeout, "\(request.op) was given up"))
        } catch let r as DemoRefusal {
            return .failure(DemoFailure(.io, r.description))
        } catch {
            return .failure(DemoFailure(.internal, String(error.localizedDescription.prefix(300))))
        }
    }

    private func perform(_ op: String, _ args: DemoArgs) async throws -> [String: DemoValue] {
        // Told once, by the next step: a minute more of a play nobody films helps no one.
        if !toldBroken, !Self.past.contains(op), let why = capture?.brokenOff {
            toldBroken = true
            throw DemoFailure(.recorder, String(why.prefix(300)))
        }
        switch op {
        case "hello":
            try args.done()
            let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? "unknown"
            return ["protocol": .number(1), "app_version": .string(version), "pid": .number(Double(getpid())), "root": .string(root.url.path),
                    "recorder": .object(["backend": .string(capture?.backend ?? "none")])]
        case "catalog":
            try args.done()
            return try catalogReply()
        case "state":
            try args.done()
            return state()
        case "show":
            let id = try args.text("surface"), job = try args.job("job")
            try args.done()
            try await show(id, job: job)
            return ["surface": .string(id)]
        case "dismiss":
            let id = try args.optionalText("surface")
            try args.done()
            return ["closed": .array(try await dismiss(id).map(DemoValue.string))]
        case "set":
            let id = try args.text("control"), value = try args.value("value"), typing = try args.milliseconds("typing_ms", upTo: 30_000)
            try args.done()
            return try await set(id, value, typing: typing)
        case "act":
            let id = try args.text("action")
            try args.done()
            guard let a = catalog.action(id) else { throw DemoFailure(.unknownControl, "no action \(id.prefix(80))") }
            guard let run = registry.action(id), isShown(a.surface) else { throw notHere(id, a.surface) }
            try run()
            try await settle()
            // A notice the action raised is on its way in: answered now, a snapshot would show it half way.
            if driver.dialogAsked {
                try await until(limits.step, "the notice to appear") { driver.sheetDepth > 0 || !driver.dialogAsked }
                try await pause(0.35)
            }
            overlay.raise()
            return ["action": .string(id), "busy": .bool(driver.busy)]
        case "select":
            guard let job = try args.job("job") else { throw DemoFailure(.badRequest, "job is missing") }
            try args.done()
            guard driver.pane == "jobs" else { throw DemoFailure(.notAvailable, "show jobs first") }
            try await loaded()
            try driver.selectJob(job)
            try await settle()
            try await loaded()
            return ["job": driver.job.map(DemoValue.string) ?? .null]
        case "scroll":
            return try await scroll(args)
        case "caption":
            let text = try args.text("text"), style = try args.optionalText("style") ?? "lower"
            let ms = try args.milliseconds("duration_ms", upTo: 600_000)
            try args.done()
            guard text.count <= 280 else { throw DemoFailure(.badValue, "a caption holds at most 280 characters") }
            guard style == "lower" || style == "title" else { throw DemoFailure(.badValue, "style is lower or title") }
            try drawOverlay()
            overlay.model.caption = .init(text: text, title: style == "title")
            overlay.expire("caption", after: ms) { [overlay] in overlay.model.caption = nil }
            try await pause(0.3)
            return [:]
        case "spotlight":
            let id = try args.text("anchor"), ms = try args.milliseconds("duration_ms", upTo: 600_000)
            try args.done()
            let r = try await place(of: id)
            overlay.model.spotlight = r
            overlay.expire("spotlight", after: ms) { [overlay] in overlay.model.spotlight = nil }
            try await pause(0.35)
            return ["frame": Self.frame(r)]
        case "cursor":
            let id = try args.text("anchor"), click = try args.flag("click") ?? false
            try args.done()
            let r = try await place(of: id)
            let first = overlay.model.pointer == nil
            overlay.model.pointer = CGPoint(x: r.midX, y: r.midY)
            try await pause(first ? 0.1 : DemoOverlayModel.move + 0.05)
            if click { overlay.model.clicks += 1; try await pause(0.45) }
            return ["frame": Self.frame(r)]
        case "clear":
            try args.done()
            overlay.clear()
            try await pause(0.3)
            return [:]
        case "window":
            let w = try args.number("width"), h = try args.number("height")
            try args.done()
            return try await resize(w, h)
        case "appearance":
            let mode = try args.text("mode")
            try args.done()
            return try await appearance(mode)
        case "activate":
            try args.done()
            DemoStage.comeForward()
            try await until(limits.step, "the app to come forward") { NSApp.isActive }
            return [:]
        case "wait":
            return try await wait(args)
        case "snapshot":
            let name = try args.text("name")
            try args.done()
            let url = try root.outFile(Self.file(name, "png"))
            let c = try recorder(), w = try window()
            do {
                let s = try await c.snapshot(window: w, to: url)
                return ["path": .string(url.path), "width": .number(Double(s.width)), "height": .number(Double(s.height)), "backend": .string(s.backend)]
            } catch { throw Self.recorderFailure(error) }
        case "record.start":
            let name = try args.text("name"), fps = try args.optionalNumber("fps") ?? 30, codec = try args.optionalText("codec") ?? "h264"
            try args.done()
            guard (1...60).contains(fps), fps == fps.rounded() else { throw DemoFailure(.badValue, "fps is a whole number from 1 to 60") }
            guard codec == "h264" || codec == "hevc" else { throw DemoFailure(.badValue, "codec is h264 or hevc") }
            let url = try root.outFile(Self.file(name, "mp4"))
            let c = try recorder(), w = try window()
            guard !c.isRecording else { throw DemoFailure(.busy, "a recording is already running") }
            do { try await c.start(window: w, to: url, fps: Int(fps), hevc: codec == "hevc") } catch { throw Self.recorderFailure(error) }
            toldBroken = false
            return ["path": .string(url.path), "backend": .string(c.backend)]
        case "record.stop":
            // What only the caller knows: that the play broke off, or how long it was.
            let partial = try args.flag("partial") ?? false, least = try args.optionalNumber("at_least_s") ?? 0
            try args.done()
            guard (0...3600).contains(least) else { throw DemoFailure(.badValue, "at_least_s is 0 to 3600") }
            let c = try recorder()
            guard c.isRecording || c.brokenOff != nil else { throw DemoFailure(.notAvailable, "no recording is running") }
            do {
                let r = try await c.stop(partial: partial, atLeast: least)
                return ["path": .string(r.url.path), "duration_s": .number(r.duration), "frames": .number(Double(r.frames)), "dropped": .number(Double(r.dropped)),
                        "width": .number(Double(r.width)), "height": .number(Double(r.height)), "backend": .string(r.backend)]
            } catch { throw Self.recorderFailure(error) }
        case "record.status":
            try args.done()
            let c = try recorder()
            var status: [String: DemoValue] = ["recording": .bool(c.isRecording), "backend": .string(c.backend)]
            if let why = c.brokenOff { status["failure"] = .string(why) }
            return status
        case "quit":
            try args.done()
            if capture?.isRecording == true { throw DemoFailure(.busy, "a recording is running: record.stop first") }
            // AppKit puts a quit off for as long as a sheet is open, so nothing may be left open. One that will not
            // close does not stop the quit: `driver.quit` ends the process whatever AppKit decides.
            overlay.detach()
            _ = try? await dismiss(nil)
            driver.quit()
            return [:]
        default:
            throw DemoFailure(.unknownOp, "no op \(op)")
        }
    }

    // MARK: - Waiting

    func until(_ seconds: Double, _ what: String, _ done: () -> Bool) async throws {
        let start = Date(), end = min(start.addingTimeInterval(seconds), DemoDeadline.end ?? .distantFuture)
        while !done() {
            guard Date() < end else {
                let waited = max(0, end.timeIntervalSince(start)).formatted(.number.precision(.fractionLength(0...1)))
                throw DemoFailure(.timeout, "waited \(waited) s for \(what)")
            }
            try await Task.sleep(for: .milliseconds(15))
        }
    }

    private func pause(_ seconds: Double) async throws { try await Task.sleep(for: .milliseconds(Int(seconds * 1000))) }

    /// Two turns of the run loop: SwiftUI applies a change on the next one and mounts what it adds after that.
    private func settle() async throws {
        try await pause(0.03)
        driver.mainWindow?.displayIfNeeded()
        try await pause(0.03)
    }

    private func loaded() async throws { try await until(limits.load, "\(driver.pane) to load") { !driver.loading } }

    private func wait(_ args: DemoArgs) async throws -> [String: DemoValue] {
        let what = try args.text("until"), surface = try args.optionalText("surface")
        let ms = try args.milliseconds("timeout_ms", upTo: 150_000) ?? 10_000
        try args.done()
        switch what {
        case "idle":
            // Idle for a moment: work that hands over to the next piece is briefly idle between them.
            var since: Date?
            try await until(ms / 1000, "the app to be idle") {
                guard !driver.busy, !driver.loading else { since = nil; return false }
                let s = since ?? Date()
                since = s
                return Date().timeIntervalSince(s) >= 0.12
            }
        case "loaded": try await until(ms / 1000, "\(driver.pane) to load") { !driver.loading }
        case "surface":
            guard let surface else { throw DemoFailure(.badRequest, "surface is missing") }
            guard catalog.surface(surface) != nil else { throw DemoFailure(.unknownSurface, "no surface \(surface.prefix(80))") }
            try await until(ms / 1000, "\(surface) to be shown") { isShown(surface) }
        default: throw DemoFailure(.badValue, "until is idle, loaded or surface")
        }
        return [:]
    }

    // MARK: - Surfaces

    /// Shown means shown: the pane is the one on screen, the surface's own state is open, and so is every parent's.
    func isShown(_ id: String) -> Bool {
        let path = catalog.path(to: id)
        guard !path.isEmpty else { return false }
        return path.allSatisfy { s in
            switch s.kind {
            case .pane: driver.pane == s.id
            case .section: registry.anchor(s.id) != nil
            default: registry.surface(s.id)?.isOpen() == true
            }
        }
    }

    private static func floats(_ s: DemoCatalog.Surface) -> Bool { s.kind == .sheet || s.kind == .popover || s.kind == .window }

    /// Sheets, popovers and windows open now, innermost first.
    private var floating: [DemoCatalog.Surface] {
        catalog.surfaces.filter { Self.floats($0) && registry.surface($0.id)?.isOpen() == true }
            .sorted { catalog.path(to: $0.id).count > catalog.path(to: $1.id).count }
    }

    func show(_ id: String, job: DemoValue?) async throws {
        guard let target = catalog.surface(id) else { throw DemoFailure(.unknownSurface, "no surface \(id.prefix(80))") }
        let path = catalog.path(to: id)
        if job != nil, path.first?.id != "jobs" { throw DemoFailure(.badValue, "job applies only to surfaces under jobs") }
        for s in floating where !path.contains(s) { try await close(s) }
        try await closeDialogs(leaving: floating.filter { $0.kind == .sheet }.count)
        for s in path { try await open(s, job: job) }
        try await settle()
        guard isShown(id) else { throw DemoFailure(.timeout, "\(target.title) did not stay open") }
        overlay.raise()
    }

    private func open(_ s: DemoCatalog.Surface, job: DemoValue?) async throws {
        switch s.kind {
        case .pane:
            if driver.pane != s.id { driver.setPane(s.id) }
            try await until(limits.mount, "\(s.title) to be shown") { driver.pane == s.id && registry.surface(s.id) != nil }
            try await settle()
            if s.id == "jobs", let job {
                try await loaded()
                try driver.selectJob(job)
                try await settle()
            }
        case .section:
            guard try await bring(s.id) != nil else { throw DemoFailure(.notAvailable, "\(s.title) has nothing to show here") }
        default:
            do { try await until(limits.mount, s.title) { registry.surface(s.id) != nil } } catch is DemoFailure {
                throw DemoFailure(.notAvailable, "\(s.id) is not wired or not offered here")
            }
            guard let entry = registry.surface(s.id), !entry.isOpen() else { return }
            if s.parent == "jobs" || s.parent == "jobs.detail" { try await loaded() }
            let depth = driver.sheetDepth
            guard try entry.open?() == true else { throw DemoFailure(.notAvailable, "\(s.title) cannot open now") }
            try await until(limits.open, "\(s.title) to open") { registry.surface(s.id)?.isOpen() == true }
            switch s.kind {
            case .sheet: try await until(limits.step, "\(s.title) to appear") { driver.sheetDepth > depth }
            case .popover: try await until(limits.step, "\(s.title) to appear") { driver.popoverShown }
            case .window: try await until(limits.step, "\(s.title) to appear") { driver.studioWindow != nil }
            default: break
            }
            // The system slides these in; a picture taken before it ends shows them half way.
            if Self.floats(s) { try await pause(0.35) }
        }
        if s.kind == .pane || s.kind == .view { try await loaded() }
    }

    private func close(_ s: DemoCatalog.Surface) async throws {
        guard let entry = registry.surface(s.id), entry.isOpen() else { return }
        guard let close = entry.close else { throw DemoFailure(.busy, "\(s.title) cannot be closed from here") }
        let depth = driver.sheetDepth
        overlay.settleOnHost()
        close()
        try await until(limits.step, "\(s.title) to close") {
            registry.surface(s.id)?.isOpen() != true && (s.kind != .sheet || depth == 0 || driver.sheetDepth < depth)
                && (s.kind != .popover || !driver.popoverShown) && (s.kind != .window || driver.studioWindow == nil)
        }
    }

    private func dismiss(_ id: String?) async throws -> [String] {
        var closed: [String] = []
        if let id {
            guard let s = catalog.surface(id) else { throw DemoFailure(.unknownSurface, "no surface \(id.prefix(80))") }
            guard s.kind != .pane, s.kind != .section else { throw DemoFailure(.badValue, "\(s.kind.rawValue)s are not dismissed; show another") }
            guard registry.surface(id)?.isOpen() == true else { throw DemoFailure(.notAvailable, "\(id) is not open") }
            for inner in floating where inner.id != id && catalog.path(to: inner.id).contains(s) { try await close(inner); closed.append(inner.id) }
            try await close(s)
            closed.append(id)
        } else {
            for s in floating { try await close(s); closed.append(s.id) }
            try await closeDialogs(leaving: 0)
        }
        try await settle()
        overlay.raise()
        return closed
    }

    private func closeDialogs(leaving expected: Int) async throws {
        // Bounded: each one closed may bring up the next in the app's queue.
        for _ in 0..<10 where driver.dialogAsked {
            // One told to close while it is still sliding in stays on screen with nothing left to close it.
            try await until(limits.step, "a dialog to appear") { driver.sheetDepth > expected || !driver.dialogAsked }
            try await pause(0.35)
            driver.clearDialogs()
            try await settle()
        }
        try await until(limits.step, "open dialogs to close") { driver.sheetDepth <= expected && !driver.dialogAsked }
    }

    private func notHere(_ id: String, _ surface: String) -> DemoFailure {
        isShown(surface) ? DemoFailure(.notAvailable, "\(id) is not wired or not offered here")
            : DemoFailure(.notAvailable, "\(id) needs \(surface): show it first")
    }

    // MARK: - Controls

    private func set(_ id: String, _ value: DemoValue, typing: Double?) async throws -> [String: DemoValue] {
        guard let known = catalog.control(id) else { throw DemoFailure(.unknownControl, "no control \(id.prefix(80))") }
        guard let c = registry.control(id), isShown(known.surface) else { throw notHere(id, known.surface) }
        if known.type == .choice, let values = known.values, !values.contains(value.string ?? "") {
            throw DemoFailure(.badValue, "\(id) takes one of: \(values.joined(separator: ", "))")
        }
        if let typing {
            guard known.type == .text, let s = value.string else { throw DemoFailure(.badValue, "typing_ms is only for text") }
            // At most 30 changes a second: more is not seen, and a long text still ends on time.
            let steps = min(s.count, max(1, Int(typing / 33)))
            if steps > 1 {
                for i in 1..<steps {
                    try registry.control(id)?.set(.string(String(s.prefix(s.count * i / steps))))
                    try await pause(typing / Double(steps) / 1000)
                }
            }
        }
        let now = registry.control(id) ?? c, want = now.canonical?(value) ?? value
        try now.set(value)
        // Read back from what is mounted now: a change that remounts the control replaces its entry.
        try await until(limits.open, "\(id) to change") { (registry.control(id) ?? c).get() == want }
        try await settle()
        try await loaded()
        return ["control": .string(id), "value": (registry.control(id) ?? c).get()]
    }

    // MARK: - Places and scrolling

    /// The anchor, scrolled into view when it is not already; nil when no view on screen carries it.
    private func bring(_ id: String) async throws -> DemoProbeView? {
        try await settle()
        if registry.anchor(id) == nil, let region = region(for: id) {
            // Rows far down a lazy list are not built yet: page through until it is, a bounded number of times.
            for step in 0...40 where registry.anchor(id) == nil {
                guard let s = registry.anchor(region)?.regionScrollView else { break }
                let v = DemoScroller(s)
                v.set(fraction: Double(step) / 40)
                try await pause(0.03)
            }
        }
        guard let p = registry.anchor(id) else { return nil }
        let whole = p.bounds.size, seen = p.seenRect.size
        if seen.height < min(whole.height, 120) || seen.width < min(whole.width, 120), let s = p.enclosingScrollView {
            try await glide(DemoScroller(s), seconds: 0.45) { $0.origin(showing: p) }
        }
        return registry.anchor(id)
    }

    private func region(for anchor: String) -> String? {
        var surface = catalog.anchor(anchor)?.surface
        while let s = surface {
            if let r = catalog.anchors.first(where: { $0.surface == s && $0.kind == .region && registry.anchor($0.id) != nil }) { return r.id }
            surface = catalog.surface(s)?.parent
        }
        return nil
    }

    private func place(of id: String) async throws -> CGRect {
        guard let known = catalog.anchor(id) else { throw DemoFailure(.unknownControl, "no anchor \(id.prefix(80))") }
        guard let p = try await bring(id), let r = registry.place(p) else { throw notHere(id, known.surface) }
        try drawOverlay()
        guard let local = overlay.local(r) else { throw DemoFailure(.internal, "the overlay is not up") }
        return local
    }

    private func drawOverlay() throws {
        guard let w = driver.mainWindow else { throw DemoFailure(.notAvailable, "the demo window is not open") }
        overlay.attach(to: w)
    }

    private static func frame(_ r: CGRect) -> DemoValue {
        .object(["x": .number(r.minX.rounded()), "y": .number(r.minY.rounded()), "width": .number(r.width.rounded()), "height": .number(r.height.rounded())])
    }

    private func scroll(_ args: DemoArgs) async throws -> [String: DemoValue] {
        let id = try args.text("region"), to = try args.value("to"), ms = try args.milliseconds("duration_ms", upTo: 60_000) ?? 600
        try args.done()
        guard let known = catalog.anchor(id), known.kind == .region else { throw DemoFailure(.unknownControl, "no region \(id.prefix(80))") }
        guard let probe = registry.anchor(id) else { throw notHere(id, known.surface) }
        guard let view = probe.regionScrollView else { throw DemoFailure(.notAvailable, "\(id) has nothing to scroll") }
        let s = DemoScroller(view)
        switch to {
        case .string("top"): try await glide(s, seconds: ms / 1000) { $0.origin(fraction: 0) }
        case .string("end"): try await glide(s, seconds: ms / 1000) { $0.origin(fraction: 1) }
        case let .number(f):
            guard (0...1).contains(f) else { throw DemoFailure(.badValue, "to is top, end, 0 to 1, or an anchor") }
            try await glide(s, seconds: ms / 1000) { $0.origin(fraction: f) }
        case let .string(a):
            guard let anchor = catalog.anchor(a) else { throw DemoFailure(.badValue, "to is top, end, 0 to 1, or an anchor") }
            guard let p = registry.anchor(a), p.isDescendant(of: view) else { throw notHere(a, anchor.surface) }
            try await glide(s, seconds: ms / 1000) { $0.origin(showing: p) }
        default: throw DemoFailure(.badValue, "to is top, end, 0 to 1, or an anchor")
        }
        return ["position": .number((s.fraction * 1000).rounded() / 1000)]
    }

    /// Moves smoothly to `target`, asked again at every step because a lazy list grows while it scrolls.
    private func glide(_ s: DemoScroller, seconds: Double, to target: (DemoScroller) -> NSPoint) async throws {
        let from = s.clip.bounds.origin, start = Date()
        while seconds > 0 {
            let t = Date().timeIntervalSince(start) / seconds
            guard t < 1 else { break }
            let e = t * t * (3 - 2 * t), end = target(s)
            s.move(to: NSPoint(x: from.x + (end.x - from.x) * e, y: from.y + (end.y - from.y) * e))
            try await Task.sleep(for: .milliseconds(12))
        }
        for _ in 0..<20 {
            let end = target(s)
            s.move(to: end)
            try await settle()
            let now = s.clip.bounds.origin, want = target(s)
            if abs(now.x - want.x) < 2, abs(now.y - want.y) < 2 { return }
        }
        throw DemoFailure(.timeout, "the list did not come to rest")
    }

    // MARK: - Window

    private func window() throws -> NSWindow {
        guard let w = driver.mainWindow else { throw DemoFailure(.notAvailable, "the demo window is not open") }
        return w
    }

    private func resize(_ width: Double, _ height: Double) async throws -> [String: DemoValue] {
        guard (640...5120).contains(width), (480...2880).contains(height) else { throw DemoFailure(.badValue, "width is 640 to 5120 and height 480 to 2880") }
        let w = try window()
        var f = w.frame
        // The top left corner stays put, as when a person drags the bottom right one.
        f.origin.y += f.height - height
        f.size = NSSize(width: width, height: height)
        w.setFrame(f, display: true)
        if let studio = driver.studioWindow { studio.setFrame(w.frame, display: true) }
        try await settle()
        let got = w.frame.size
        guard abs(got.width - width) < 1, abs(got.height - height) < 1 else {
            throw DemoFailure(.badValue, "the window can only be \(Int(got.width)) by \(Int(got.height)) here")
        }
        return ["window": windowValue()]
    }

    private func appearance(_ mode: String) async throws -> [String: DemoValue] {
        let name: NSAppearance.Name?
        switch mode {
        case "light": name = .aqua
        case "dark": name = .darkAqua
        case "system": name = nil
        default: throw DemoFailure(.badValue, "mode is light, dark or system")
        }
        NSApp.appearance = name.flatMap(NSAppearance.init(named:))
        try await settle()
        if let name { try await until(limits.step, "\(mode) to apply") { driver.mainWindow.map { Self.look($0) == name } ?? true } }
        return ["appearance": .string(currentAppearance)]
    }

    private static func look(_ w: NSWindow) -> NSAppearance.Name { w.effectiveAppearance.bestMatch(from: [.aqua, .darkAqua]) ?? .aqua }
    private var currentAppearance: String { driver.mainWindow.map { Self.look($0) == .darkAqua ? "dark" : "light" } ?? "light" }

    private func windowValue() -> DemoValue {
        guard let w = driver.mainWindow else { return .null }
        return .object(["id": .number(Double(w.windowNumber)), "width": .number(w.frame.width), "height": .number(w.frame.height), "scale": .number(w.backingScaleFactor)])
    }

    // MARK: - Replies

    private func state() -> [String: DemoValue] {
        let open = catalog.surfaces.filter { $0.kind != .section && isShown($0.id) }.map { DemoValue.string($0.id) }
        let events = DemoEvents.shared.events.map {
            DemoValue.object(["seq": .number(Double($0.seq)), "kind": .string($0.kind), "detail": .string($0.detail)])
        }
        return ["pane": .string(driver.pane), "surfaces": .array(open), "job": driver.job.map(DemoValue.string) ?? .null,
                "busy": .bool(driver.busy || driver.loading), "window": windowValue(), "appearance": .string(currentAppearance), "events": .array(events)]
    }

    private func catalogReply() throws -> [String: DemoValue] {
        let raw = try JSONSerialization.jsonObject(with: JSONEncoder().encode(catalog))
        guard case var .object(o)? = DemoValue(raw) else { throw DemoFailure(.internal, "the catalog did not encode") }
        func marked(_ key: String, _ mounted: (String, String) -> Bool) {
            guard case let .array(list)? = o[key] else { return }
            o[key] = .array(list.map { item in
                guard case var .object(e) = item, let id = e["id"]?.string else { return item }
                e["mounted"] = .bool(mounted(id, e["surface"]?.string ?? ""))
                return .object(e)
            })
        }
        marked("surfaces") { id, _ in isShown(id) }
        marked("controls") { id, s in registry.control(id) != nil && isShown(s) }
        marked("actions") { id, s in registry.action(id) != nil && isShown(s) }
        marked("anchors") { id, _ in registry.anchor(id) != nil }
        return o
    }

    private func recorder() throws -> DemoCapture {
        guard let capture else { throw DemoFailure(.recorder, "this build of the demo app has no recorder") }
        return capture
    }

    private static func recorderFailure(_ error: Error) -> DemoFailure {
        error as? DemoFailure ?? DemoFailure(.recorder, String(error.localizedDescription.prefix(300)))
    }

    private static func file(_ name: String, _ ext: String) -> String { name.hasSuffix("." + ext) ? name : name + "." + ext }
}

/// Reads a request's arguments; `done` refuses any it was not asked for, so a misspelt one is never ignored.
final class DemoArgs {
    private let all: [String: DemoValue]
    private var read: Set<String> = []

    init(_ all: [String: DemoValue]) { self.all = all }

    private func take(_ key: String) -> DemoValue? {
        read.insert(key)
        if case .null? = all[key] { return nil }
        return all[key]
    }

    func value(_ key: String) throws -> DemoValue {
        guard let v = take(key) else { throw DemoFailure(.badRequest, "\(key) is missing") }
        return v
    }

    func optionalText(_ key: String) throws -> String? {
        guard let v = take(key) else { return nil }
        guard let s = v.string, !s.isEmpty else { throw DemoFailure(.badRequest, "\(key) must be a string that is not empty") }
        return s
    }

    func text(_ key: String) throws -> String {
        guard let s = try optionalText(key) else { throw DemoFailure(.badRequest, "\(key) is missing") }
        return s
    }

    func optionalNumber(_ key: String) throws -> Double? {
        guard let v = take(key) else { return nil }
        guard let n = v.number else { throw DemoFailure(.badRequest, "\(key) must be a number") }
        return n
    }

    func number(_ key: String) throws -> Double {
        guard let n = try optionalNumber(key) else { throw DemoFailure(.badRequest, "\(key) is missing") }
        return n
    }

    func milliseconds(_ key: String, upTo limit: Double) throws -> Double? {
        guard let n = try optionalNumber(key) else { return nil }
        guard (0...limit).contains(n) else { throw DemoFailure(.badValue, "\(key) is 0 to \(Int(limit))") }
        return n
    }

    func flag(_ key: String) throws -> Bool? {
        guard let v = take(key) else { return nil }
        guard let b = v.bool else { throw DemoFailure(.badRequest, "\(key) must be true or false") }
        return b
    }

    /// A posting key or a 1-based index.
    func job(_ key: String) throws -> DemoValue? {
        guard let v = take(key) else { return nil }
        if let s = v.string, !s.isEmpty { return v }
        if let n = v.number, n >= 1, n <= 1_000_000, n == n.rounded() { return v }
        throw DemoFailure(.badRequest, "\(key) must be a posting key or an index from 1")
    }

    func done() throws {
        if let extra = all.keys.filter({ !read.contains($0) }).min() { throw DemoFailure(.badRequest, "unknown argument \(extra.prefix(40))") }
    }
}

/// Moves an AppKit scroll view. AppKit's own constraint says where its ends are, insets included.
@MainActor
struct DemoScroller {
    let view: NSScrollView
    var clip: NSClipView { view.contentView }
    init(_ view: NSScrollView) { self.view = view }

    private func constrained(_ p: NSPoint) -> NSPoint { clip.constrainBoundsRect(NSRect(origin: p, size: clip.bounds.size)).origin }
    private var ends: (top: CGFloat, end: CGFloat) {
        let x = clip.bounds.origin.x, low = constrained(NSPoint(x: x, y: -1e7)).y, high = constrained(NSPoint(x: x, y: 1e7)).y
        return clip.isFlipped ? (low, high) : (high, low)
    }

    var fraction: Double {
        let e = ends
        return abs(e.end - e.top) < 1 ? 0 : min(1, max(0, (clip.bounds.origin.y - e.top) / (e.end - e.top)))
    }

    func origin(fraction f: Double) -> NSPoint {
        let e = ends
        return NSPoint(x: clip.bounds.origin.x, y: e.top + (e.end - e.top) * f)
    }

    /// Where the view's top left corner sits a little inside this one's.
    func origin(showing v: NSView) -> NSPoint {
        let r = v.convert(v.bounds, to: clip)
        let y = clip.isFlipped ? r.minY - 12 - view.contentInsets.top : r.maxY + 12 - clip.bounds.height + view.contentInsets.top
        return constrained(NSPoint(x: r.minX - 12, y: y))
    }

    func move(to p: NSPoint) {
        clip.scroll(to: constrained(p))
        view.reflectScrolledClipView(clip)
    }

    func set(fraction f: Double) { move(to: origin(fraction: f)) }
}
#endif
