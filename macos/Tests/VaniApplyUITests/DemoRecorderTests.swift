#if !MAC_APP_STORE
import AppKit
import AVFoundation
import SwiftUI
import XCTest
@testable import VaniApply

/// Records real windows and reads the files back. The windows are ordered in, because the recorder refuses one that is
/// not, but fully transparent, and the process never becomes an app that can take focus.
@MainActor
final class DemoRecorderTests: XCTestCase {
    private var dir: URL!
    private var windows: [NSWindow] = []

    override func setUp() async throws {
        dir = FileManager.default.temporaryDirectory.appendingPathComponent("demo-recorder-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
    }

    override func tearDown() async throws {
        XCTAssertFalse(NSApplication.shared.isActive, "the test process must not take focus")
        windows.forEach { $0.close() }
        windows = []
        try? FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: dir.path)
        try? FileManager.default.removeItem(at: dir)
    }

    // MARK: - Helpers

    /// A real stall of the main thread, which `Task.sleep` would not be.
    private func blockMainThread(for seconds: TimeInterval) { Thread.sleep(forTimeInterval: seconds) }

    /// A plain colour, so a frame of the file can be checked by its pixels.
    private final class Swatch: NSView {
        var color: NSColor { didSet { layer?.backgroundColor = color.cgColor } }
        init(_ color: NSColor) {
            self.color = color
            super.init(frame: .zero)
            wantsLayer = true
            layer?.backgroundColor = color.cgColor
        }
        required init?(coder: NSCoder) { nil }
    }

    /// Hides whatever window it lands in, before that window is ordered in. For windows SwiftUI makes.
    private struct Hidden: NSViewRepresentable {
        final class V: NSView {
            override func viewWillMove(toWindow w: NSWindow?) { w?.alphaValue = 0 }
        }
        func makeNSView(context: Context) -> V { V() }
        func updateNSView(_ v: V, context: Context) { v.window?.alphaValue = 0 }
    }

    private static let red = NSColor(srgbRed: 1, green: 0, blue: 0, alpha: 1)
    private static let green = NSColor(srgbRed: 0, green: 1, blue: 0, alpha: 1)
    private static let blue = NSColor(srgbRed: 0, green: 0, blue: 1, alpha: 1)

    private func window(_ view: NSView, _ size: CGSize = CGSize(width: 320, height: 200), at origin: CGPoint = CGPoint(x: 80, y: 80),
                        order: Bool = true) -> NSWindow {
        let w = NSWindow(contentRect: CGRect(origin: origin, size: size), styleMask: [.borderless], backing: .buffered, defer: false)
        w.isReleasedWhenClosed = false
        w.alphaValue = 0
        w.hasShadow = false
        w.contentView = view
        if order { w.orderFrontRegardless() }
        windows.append(w)
        return w
    }

    /// Spelled out where the recorder is used: the control server's protocol adds overloads that differ in type only.
    private typealias Shot = (width: Int, height: Int, backend: DemoRecorderBackend)

    /// In-process, and seeing the transparent test windows as opaque. Without Metal nothing here can run.
    private func recorder(maxDuration: Double = DemoRecorder.maxDuration) throws -> DemoRecorder {
        guard MTLCreateSystemDefaultDevice() != nil else { throw XCTSkip("no Metal device: the recorder was NOT tested") }
        // Patient, because a busy test machine holds the main thread for longer than a real take may be frozen.
        return DemoRecorder(backend: .inProcess, maxDuration: maxDuration, patience: 10, opacity: { _ in 1 })
    }

    private func url(_ name: String = "take.mp4") -> URL { dir.appendingPathComponent(name) }

    private func files() throws -> [String] { try FileManager.default.contentsOfDirectory(atPath: dir.path).sorted() }

    /// A picture file as sRGB pixels, from its top left. By way of Core Graphics, which honours the file's profile;
    /// `NSBitmapImageRep.colorAt` does not.
    private struct Picture {
        let width: Int, height: Int
        private let bytes: [UInt8]

        init(_ url: URL) throws {
            let source = try XCTUnwrap(CGImageSourceCreateWithURL(url as CFURL, nil))
            let image = try XCTUnwrap(CGImageSourceCreateImageAtIndex(source, 0, nil))
            let (w, h) = (image.width, image.height)
            var bytes = [UInt8](repeating: 0, count: w * h * 4)
            let drawn = bytes.withUnsafeMutableBytes { p in
                guard let c = CGContext(data: p.baseAddress, width: w, height: h, bitsPerComponent: 8, bytesPerRow: w * 4,
                                        space: CGColorSpace(name: CGColorSpace.sRGB)!,
                                        bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else { return false }
                c.draw(image, in: CGRect(x: 0, y: 0, width: w, height: h))
                return true
            }
            XCTAssertTrue(drawn)
            (width, height, self.bytes) = (w, h, bytes)
        }

        subscript(_ x: Int, _ y: Int) -> SIMD3<Int> {
            let i = (y * width + x) * 4
            return SIMD3(Int(bytes[i]), Int(bytes[i + 1]), Int(bytes[i + 2]))
        }
    }

    private struct Movie {
        var times: [CMTime] = []
        var duration = 0.0
        var size = CGSize.zero
        var codec: FourCharCode = 0
        /// Per frame, the colours at the points asked for (fractions of the picture from its top left).
        var pixels: [[SIMD3<Int>]] = []
    }

    private func read(_ url: URL, at points: [CGPoint] = [CGPoint(x: 0.5, y: 0.5)]) async throws -> Movie {
        let asset = AVURLAsset(url: url)
        let tracks = try await asset.loadTracks(withMediaType: .video)
        let track = try XCTUnwrap(tracks.first)
        XCTAssertEqual(tracks.count, 1)
        var movie = Movie()
        movie.duration = try await asset.load(.duration).seconds
        movie.size = try await track.load(.naturalSize)
        if let format = try await track.load(.formatDescriptions).first { movie.codec = CMFormatDescriptionGetMediaSubType(format) }
        let reader = try AVAssetReader(asset: asset)
        let output = AVAssetReaderTrackOutput(track: track, outputSettings: [kCVPixelBufferPixelFormatTypeKey as String: kCVPixelFormatType_32BGRA])
        reader.add(output)
        XCTAssertTrue(reader.startReading())
        while let sample = output.copyNextSampleBuffer() {
            guard let buffer = sample.imageBuffer else { continue }
            movie.times.append(sample.presentationTimeStamp)
            movie.pixels.append(points.map { Self.pixel(buffer, $0) })
        }
        XCTAssertEqual(reader.status, .completed, "\(String(describing: reader.error))")
        return movie
    }

    private static func pixel(_ buffer: CVPixelBuffer, _ at: CGPoint) -> SIMD3<Int> {
        CVPixelBufferLockBaseAddress(buffer, .readOnly)
        defer { CVPixelBufferUnlockBaseAddress(buffer, .readOnly) }
        let w = CVPixelBufferGetWidth(buffer), h = CVPixelBufferGetHeight(buffer)
        let x = min(w - 1, Int(at.x * CGFloat(w))), y = min(h - 1, Int(at.y * CGFloat(h)))
        let p = CVPixelBufferGetBaseAddress(buffer)!.assumingMemoryBound(to: UInt8.self) + y * CVPixelBufferGetBytesPerRow(buffer) + x * 4
        return SIMD3(Int(p[2]), Int(p[1]), Int(p[0]))
    }

    private func near(_ a: SIMD3<Int>, _ c: NSColor, _ tolerance: Int = 40) -> Bool {
        let c = c.usingColorSpace(.sRGB)!
        let want = SIMD3(Int(c.redComponent * 255), Int(c.greenComponent * 255), Int(c.blueComponent * 255))
        return (0..<3).allSatisfy { abs(a[$0] - want[$0]) <= tolerance }
    }

    /// The file as a whole: what the result says, constant frame times, nothing left beside it.
    private func check(_ r: DemoRecordingResult, _ m: Movie, fps: Int, file: StaticString = #filePath, line: UInt = #line) throws {
        XCTAssertEqual(m.times.count, r.frames, "frames in the file", file: file, line: line)
        XCTAssertGreaterThan(r.frames, 0, file: file, line: line)
        for (i, t) in m.times.enumerated() {
            XCTAssertEqual(CMTimeCompare(t, CMTime(value: CMTimeValue(i), timescale: CMTimeScale(fps))), 0, "frame \(i) is at \(t.seconds)", file: file, line: line)
        }
        XCTAssertEqual(r.duration, Double(r.frames) / Double(fps), accuracy: 1e-9, file: file, line: line)
        XCTAssertEqual(m.duration, r.duration, accuracy: 0.002, file: file, line: line)
        XCTAssertEqual(m.size, CGSize(width: r.width, height: r.height), file: file, line: line)
        XCTAssertEqual(r.width % 2, 0, file: file, line: line)
        XCTAssertEqual(r.height % 2, 0, file: file, line: line)
        XCTAssertLessThanOrEqual(r.dropped, r.frames, file: file, line: line)
        XCTAssertEqual(try files(), [r.url.lastPathComponent], "nothing else may be left", file: file, line: line)
    }

    private func assertThrows(_ want: DemoRecorderError, file: StaticString = #filePath, line: UInt = #line, _ body: () async throws -> Void) async {
        do {
            try await body()
            XCTFail("no error; expected \(want)", file: file, line: line)
        } catch {
            XCTAssertEqual(error as? DemoRecorderError, want, file: file, line: line)
        }
    }

    private func waitForFailure(_ r: DemoRecorder) async throws {
        let end = Date().addingTimeInterval(20)
        while r.status.state != .failed, Date() < end { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertEqual(r.status.state, .failed)
        XCTAssertNotNil(r.status.failure)
    }

    // MARK: - The movie

    func testAColourChangeHalfWayIsInTheFileAtItsTime() async throws {
        let swatch = Swatch(Self.red), w = window(swatch), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        XCTAssertEqual(r.status.state, .recording)
        XCTAssertGreaterThan(r.status.frames, 0, "start returns once a picture is in the file")
        let began = Date()
        try await Task.sleep(for: .seconds(1))
        swatch.color = Self.blue
        let changed = Date().timeIntervalSince(began)
        try await Task.sleep(for: .seconds(1))
        let ran = Date().timeIntervalSince(began)
        let result: DemoRecordingResult = try await r.stop()
        XCTAssertEqual(r.status.state, .idle)
        let movie = try await read(result.url)
        try check(result, movie, fps: 30)
        XCTAssertEqual(result.backend, .inProcess)
        XCTAssertEqual(result.width, Int(320 * w.backingScaleFactor), "retina pixels")
        XCTAssertEqual(result.height, Int(200 * w.backingScaleFactor))
        XCTAssertEqual(movie.codec, kCMVideoCodecType_H264)
        XCTAssertEqual(result.duration, ran, accuracy: 0.5, "the movie is as long as the recording was")

        XCTAssertTrue(near(movie.pixels.first![0], Self.red), "\(movie.pixels.first![0])")
        XCTAssertTrue(near(movie.pixels.last![0], Self.blue), "\(movie.pixels.last![0])")
        let turn = try XCTUnwrap(movie.pixels.firstIndex { near($0[0], Self.blue) })
        XCTAssertEqual(Double(turn) / 30, changed, accuracy: 0.6, "the change is where it happened")
        XCTAssertTrue(movie.pixels[turn...].allSatisfy { near($0[0], Self.blue) }, "no red frame after the change")
    }

    func testAWindowThatNeverChangesGivesAFullLengthMovie() async throws {
        let w = window(Swatch(Self.green)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url(), fps: 20, codec: .hevc))
        let began = Date()
        try await Task.sleep(for: .seconds(1.5))
        let ran = Date().timeIntervalSince(began)
        let result: DemoRecordingResult = try await r.stop()
        let movie = try await read(result.url)
        try check(result, movie, fps: 20)
        XCTAssertEqual(movie.codec, kCMVideoCodecType_HEVC)
        XCTAssertEqual(result.duration, ran, accuracy: 0.5)
        XCTAssertTrue(movie.pixels.allSatisfy { near($0[0], Self.green) })
    }

    func testStoppingAtOnceStillGivesAReadableMovie() async throws {
        let w = window(Swatch(Self.green)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        let result: DemoRecordingResult = try await r.stop()
        try check(result, try await read(result.url), fps: 30)
    }

    /// The main thread is held for a second: the movie keeps its length and says how much of it is repeated.
    func testABlockedMainThreadIsReportedAsDroppedFrames() async throws {
        let w = window(Swatch(Self.green)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        blockMainThread(for: 1)
        let result: DemoRecordingResult = try await r.stop()
        try check(result, try await read(result.url), fps: 30)
        XCTAssertGreaterThanOrEqual(result.frames, 28)
        XCTAssertGreaterThanOrEqual(result.dropped, 20)
    }

    func testAnOddSizedWindowGivesEvenSidesAndIsNotScaled() async throws {
        let w = window(Swatch(Self.red), CGSize(width: 301, height: 151)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        let result: DemoRecordingResult = try await r.stop()
        try check(result, try await read(result.url), fps: 30)
        XCTAssertLessThanOrEqual(abs(CGFloat(result.width) - 301 * w.backingScaleFactor), 1)
    }

    func testResizingKeepsTheFrameAndLetterboxes() async throws {
        let w = window(Swatch(Self.red), CGSize(width: 320, height: 200)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        // Sizes a drag passes through, then one far wider than tall, then a tiny one.
        for i in 0..<20 {
            w.setFrame(CGRect(x: 80, y: 80, width: 320 + i * 7, height: 200 - i * 3), display: true)
            try await Task.sleep(for: .milliseconds(15))
        }
        w.setFrame(CGRect(x: 80, y: 80, width: 640, height: 100), display: true)
        try await Task.sleep(for: .milliseconds(700))
        let result: DemoRecordingResult = try await r.stop()
        let movie = try await read(result.url, at: [CGPoint(x: 0.5, y: 0.5), CGPoint(x: 0.5, y: 0.05), CGPoint(x: 0.5, y: 0.95), CGPoint(x: 0.03, y: 0.5)])
        try check(result, movie, fps: 30)
        XCTAssertEqual(result.width, Int(320 * w.backingScaleFactor), "the starting size")
        let last = movie.pixels.last!
        XCTAssertTrue(near(last[0], Self.red), "\(last)")
        XCTAssertTrue(near(last[3], Self.red), "the wide window reaches the sides: \(last)")
        XCTAssertFalse(near(last[1], Self.red), "bars above: \(last)")
        XCTAssertFalse(near(last[2], Self.red), "bars below: \(last)")
    }

    // MARK: - Everything over the window

    func testSheetsPanelsAndPopoversAreInThePictureAtTheirPlaces() async throws {
        let base = Swatch(Self.red), w = window(base, CGSize(width: 400, height: 300)), r = try recorder()
        let panel = NSPanel(contentRect: CGRect(x: w.frame.minX + 300, y: w.frame.minY + 200, width: 80, height: 80),
                            styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        panel.isReleasedWhenClosed = false
        panel.alphaValue = 0
        panel.contentView = Swatch(Self.blue)
        w.addChildWindow(panel, ordered: .above)
        windows.append(panel)
        try await Task.sleep(for: .milliseconds(100))
        XCTAssertTrue(DemoScene.family(of: w).contains(panel))

        let shot: Shot = try await r.snapshot(window: w, to: url("panel.png"))
        let png = try Picture(url("panel.png"))
        XCTAssertEqual(png.width, shot.width)
        XCTAssertEqual(png.height, shot.height)
        XCTAssertEqual(shot.width, Int(400 * w.backingScaleFactor))
        func color(_ x: CGFloat, _ yFromTop: CGFloat) -> SIMD3<Int> {
            png[Int(x * w.backingScaleFactor), Int(yFromTop * w.backingScaleFactor)]
        }
        XCTAssertTrue(near(color(340, 60), Self.blue, 8), "inside the panel: \(color(340, 60))")
        XCTAssertTrue(near(color(290, 60), Self.red, 8), "left of it")
        XCTAssertTrue(near(color(390, 60), Self.red, 8), "right of it")
        XCTAssertTrue(near(color(340, 110), Self.red, 8), "below it")
        XCTAssertTrue(near(color(340, 250), Self.red, 8), "not mirrored")
    }

    private final class Toggles: ObservableObject {
        @Published var sheet = false
        @Published var popover = false
    }

    private struct Host: View {
        @ObservedObject var t: Toggles
        var body: some View {
            VStack {
                Color.clear.frame(width: 20, height: 20)
                    .popover(isPresented: $t.popover, arrowEdge: .bottom) {
                        Color(nsColor: DemoRecorderTests.blue).frame(width: 120, height: 80).background(Hidden())
                    }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
            .background(Color(nsColor: DemoRecorderTests.red))
            .sheet(isPresented: $t.sheet) {
                Color(nsColor: DemoRecorderTests.green).frame(width: 160, height: 100).background(Hidden())
            }
        }
    }

    /// The windows SwiftUI itself makes, not ones built by the test.
    func testSwiftUISheetsAndPopoversAreRecorded() async throws {
        let toggles = Toggles(), w = window(NSHostingView(rootView: Host(t: toggles)), CGSize(width: 420, height: 320)), r = try recorder()
        func settle(_ what: String, _ ready: () -> Bool) async throws {
            let end = Date().addingTimeInterval(15)
            while !ready(), Date() < end { try await Task.sleep(for: .milliseconds(20)) }
            XCTAssertTrue(ready(), "\(what) never appeared")
            try await Task.sleep(for: .milliseconds(700))
        }
        func share(_ c: NSColor, _ name: String) async throws -> Double {
            let _: Shot = try await r.snapshot(window: w, to: url(name))
            let png = try Picture(url(name))
            var hits = 0, all = 0
            for x in stride(from: 0, to: png.width, by: 8) {
                for y in stride(from: 0, to: png.height, by: 8) {
                    all += 1
                    if near(png[x, y], c, 30) { hits += 1 }
                }
            }
            return Double(hits) / Double(all)
        }
        toggles.sheet = true
        try await settle("the sheet") { w.attachedSheet != nil }
        XCTAssertEqual(w.attachedSheet?.alphaValue, 0, "the sheet must stay invisible to the person")
        let sheet = try await share(Self.green, "sheet.png")
        XCTAssertGreaterThan(sheet, 0.08, "160x100 of 420x320 is 0.12")
        toggles.sheet = false
        let end = Date().addingTimeInterval(15)
        while w.attachedSheet != nil, Date() < end { try await Task.sleep(for: .milliseconds(20)) }

        toggles.popover = true
        try await settle("the popover") { !(w.childWindows ?? []).isEmpty }
        XCTAssertEqual(w.childWindows?.first?.alphaValue, 0, "the popover must stay invisible to the person")
        let popover = try await share(Self.blue, "popover.png")
        XCTAssertGreaterThan(popover, 0.04, "120x80 of 420x320 is 0.07")
        toggles.popover = false
    }

    /// Text lives in backing stores no other layer can show, so it is drawn again: the right way up, in its colour, and
    /// anew when it changes in the same layer.
    func testTextIsUprightInItsColourAndFollowsChanges() async throws {
        @MainActor final class Ink: ObservableObject { @Published var color = DemoRecorderTests.green }
        struct Letter: View {
            @ObservedObject var ink: Ink
            var body: some View {
                Text("L").font(.system(size: 150, weight: .black)).foregroundStyle(Color(nsColor: ink.color))
                    .frame(maxWidth: .infinity, maxHeight: .infinity).background(Color(nsColor: DemoRecorderTests.blue))
            }
        }
        let ink = Ink(), w = window(NSHostingView(rootView: Letter(ink: ink)), CGSize(width: 200, height: 200))
        let r = try recorder()
        try await Task.sleep(for: .milliseconds(300))
        // Where the letter is: its foot reaches right at the bottom only.
        let grid = (0..<20).flatMap { y in (0..<20).map { CGPoint(x: (Double($0) + 0.5) / 20, y: (Double(y) + 0.5) / 20) } }
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .milliseconds(400))
        ink.color = Self.red
        try await Task.sleep(for: .milliseconds(900))
        let result: DemoRecordingResult = try await r.stop()
        let movie = try await read(result.url, at: grid)
        try check(result, movie, fps: 30)
        for (frame, color) in [(movie.pixels.first!, Self.green), (movie.pixels.last!, Self.red)] {
            let hits = grid.indices.filter { near(frame[$0], color, 60) }.map { grid[$0] }
            XCTAssertGreaterThan(hits.count, 12, "the letter is missing")
            let top = hits.map(\.y).min() ?? 0, bottom = hits.map(\.y).max() ?? 0
            let head = hits.filter { $0.y == top }.count, foot = hits.filter { $0.y == bottom }.count
            XCTAssertGreaterThan(foot, head, "upside down: \(hits)")
        }
        XCTAssertFalse(movie.pixels.last!.contains { near($0, Self.green, 60) }, "old text is left")
    }

    /// A symbol is a black image that Core Animation tints. If a macOS release changes how, this is what says so.
    func testSymbolsKeepTheirTint() async throws {
        let w = window(NSHostingView(rootView: Image(systemName: "square.fill").resizable().foregroundStyle(Color(nsColor: Self.green))
            .frame(width: 100, height: 100).frame(maxWidth: .infinity, maxHeight: .infinity).background(Color(nsColor: Self.blue))),
                       CGSize(width: 200, height: 200))
        let r = try recorder()
        try await Task.sleep(for: .milliseconds(300))
        let _: Shot = try await r.snapshot(window: w, to: url("symbol.png"))
        let png = try Picture(url("symbol.png"))
        XCTAssertTrue(near(png[png.width / 2, png.height / 2], Self.green, 8), "\(png[png.width / 2, png.height / 2])")
        XCTAssertTrue(near(png[4, 4], Self.blue, 8), "\(png[4, 4])")
    }

    /// With no time to spare for refreshing, every drawing still gets its turn.
    func testDrawingsAreRefreshedInTurnWithinTheBudget() throws {
        final class Counter: CALayer {
            var drawn = 0
            override func draw(in ctx: CGContext) {
                drawn += 1
                ctx.setFillColor(CGColor(gray: 1, alpha: 1))
                ctx.fill(bounds)
            }
        }
        let w = window(Swatch(Self.red))
        let parent = try XCTUnwrap(w.contentView?.layer)
        let layers = (0..<20).map { i in
            let l = Counter()
            // Core Animation keeps the drawing of a small layer as an image that can be shown as it is.
            l.frame = CGRect(x: i * 10, y: 0, width: 100, height: 100)
            parent.addSublayer(l)
            l.setNeedsDisplay()
            l.displayIfNeeded()
            l.drawn = 0
            return l
        }
        let drawings = DemoLayerDrawings(budget: 1e-9)
        func pass() { drawings.beginFrame(); _ = DemoLayerNode(parent, drawings: drawings) }
        pass()
        XCTAssertEqual(layers.map(\.drawn), Array(repeating: 1, count: 20), "new layers are drawn at once")
        pass()
        XCTAssertLessThan(layers.map(\.drawn).reduce(0, +), 30, "known ones wait for their turn")
        layers[3].bounds.size.width = 101
        let before = layers[3].drawn
        pass()
        XCTAssertGreaterThan(layers[3].drawn, before, "a resized one does not wait")
        layers.forEach { $0.drawn = 0 }
        for _ in 0..<DemoLayerDrawings.longestTurn { pass() }
        XCTAssertEqual(layers.map(\.drawn), Array(repeating: 1, count: 20), "each is refreshed once in a full turn")
        let generous = DemoLayerDrawings(budget: 10)
        layers.forEach { $0.drawn = 0 }
        for _ in 0..<3 { generous.beginFrame(); _ = DemoLayerNode(parent, drawings: generous) }
        XCTAssertEqual(layers.map(\.drawn), Array(repeating: 3, count: 20), "with time for all, all are fresh")
    }

    // MARK: - What must fail, and leave nothing

    func testStopWithoutStart() async throws {
        let r = try recorder()
        await assertThrows(.notRecording) { let _: DemoRecordingResult = try await r.stop() }
        r.cancel()
        XCTAssertEqual(r.status.state, .idle)
    }

    func testStartingTwiceIsRefusedAndTheFirstRecordingGoesOn() async throws {
        let w = window(Swatch(Self.red)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        await assertThrows(.busy("a recording is recording")) {
            try await r.start(window: w, options: DemoRecordingOptions(url: self.url("second.mp4")))
        }
        // A second recorder writing the same file would share its partial file.
        let other = try recorder()
        await assertThrows(.busy("take.mp4 is already being recorded")) {
            try await other.start(window: w, options: DemoRecordingOptions(url: self.url()))
        }
        XCTAssertEqual(other.status.state, .idle)
        let result: DemoRecordingResult = try await r.stop()
        try check(result, try await read(result.url), fps: 30)
        await assertThrows(.notRecording) { let _: DemoRecordingResult = try await r.stop() }
        // And the recorder can be used again. (Either take may be an incomplete one on a stalled machine.)
        try FileManager.default.removeItem(at: result.url)
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        let again: DemoRecordingResult = try await r.stop()
        try check(again, try await read(again.url), fps: 30)
    }

    func testBadOptions() async throws {
        let w = window(Swatch(Self.red)), r = try recorder()
        for fps in [0, -1, 61, Int.max] {
            await assertThrows(.badOptions("\(fps) frames a second is outside 1 to 60")) {
                try await r.start(window: w, options: DemoRecordingOptions(url: self.url(), fps: fps))
            }
        }
        for name in ["take", "take.mov", ".mp4"] {
            await assertThrows(.badOptions("\(name) is not an .mp4 file")) {
                try await r.start(window: w, options: DemoRecordingOptions(url: self.url(name)))
            }
        }
        await assertThrows(.badOptions("take.jpg is not a .png file")) { let _: Shot = try await r.snapshot(window: w, to: self.url("take.jpg")) }
        XCTAssertEqual(try files(), [])
        XCTAssertEqual(r.status.state, .idle)
    }

    func testPathsThatCannotBeWritten() async throws {
        let w = window(Swatch(Self.red)), r = try recorder()
        await assertThrows(.unwritable("the folder missing does not exist")) {
            try await r.start(window: w, options: DemoRecordingOptions(url: self.dir.appendingPathComponent("missing/take.mp4")))
        }
        try FileManager.default.createDirectory(at: url("folder.mp4"), withIntermediateDirectories: true)
        await assertThrows(.unwritable("folder.mp4 is a folder")) {
            try await r.start(window: w, options: DemoRecordingOptions(url: self.url("folder.mp4")))
        }
        try FileManager.default.setAttributes([.posixPermissions: 0o500], ofItemAtPath: dir.path)
        let name = dir.lastPathComponent
        await assertThrows(.unwritable("the folder \(name) is read-only")) {
            try await r.start(window: w, options: DemoRecordingOptions(url: self.url()))
        }
        await assertThrows(.unwritable("the folder \(name) is read-only")) { let _: Shot = try await r.snapshot(window: w, to: self.url("a.png")) }
        try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: dir.path)
        XCTAssertEqual(try files(), ["folder.mp4"])
        XCTAssertEqual(r.status.state, .idle)
    }

    /// An earlier take survives a recording that breaks off and is replaced by one that completes.
    func testAnExistingFileIsReplacedOnlyByACompleteOne() async throws {
        let old = Data("an earlier take".utf8)
        try old.write(to: url())
        // What a crashed run leaves behind does not get in the way.
        try Data("half a file".utf8).write(to: url(".partial-take.mp4"))
        let w = window(Swatch(Self.red)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        XCTAssertEqual(try Data(contentsOf: url()), old, "untouched while recording")
        r.cancel()
        XCTAssertEqual(r.status.state, .idle)
        XCTAssertEqual(try Data(contentsOf: url()), old, "untouched after a cancelled take")
        XCTAssertEqual(try files(), ["take.mp4"])

        // The name follows the verdict. A stalled test machine drops frames, and such a take rightly does not replace
        // the file; that a good one does, whatever the machine, is testTheNameFollowsTheVerdict.
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        let result: DemoRecordingResult = try await r.stop()
        if result.problem == nil {
            XCTAssertEqual(result.url, url())
        } else {
            XCTAssertEqual(result.url, url("incomplete-take.mp4"))
            XCTAssertEqual(try Data(contentsOf: url()), old)
            try FileManager.default.removeItem(at: url())
        }
        try check(result, try await read(result.url), fps: 30)
    }

    func testTheNameFollowsTheVerdict() throws {
        for (good, there) in [(false, ["incomplete-take.mp4": "new", "take.mp4": "old"]), (true, ["take.mp4": "new"])] {
            try Data("old".utf8).write(to: url())
            let file = try DemoOutputFile(url())
            try file.prepare()
            try Data("new".utf8).write(to: file.partial)
            XCTAssertEqual(try file.commit(good: good).lastPathComponent, good ? "take.mp4" : "incomplete-take.mp4")
            XCTAssertEqual(try Dictionary(uniqueKeysWithValues: files().map { ($0, try String(contentsOf: url($0), encoding: .utf8)) }), there)
            for f in try files() { try FileManager.default.removeItem(at: url(f)) }
        }
        // One that cannot be named is an error, not a take that is quietly gone.
        let file = try DemoOutputFile(url())
        XCTAssertThrowsError(try file.commit()) { XCTAssertTrue("\($0.localizedDescription)".contains("take.mp4"), "\($0)") }
    }

    func testClosingTheWindowEndsWithAnErrorAndNoFile() async throws {
        let w = window(Swatch(Self.red)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .milliseconds(200))
        w.close()
        XCTAssertEqual(r.status.state, .failed, "known at once, so a stop right after cannot succeed")
        XCTAssertEqual(try files(), [])
        await assertThrows(.windowClosed) { let _: DemoRecordingResult = try await r.stop() }
        await assertThrows(.notRecording) { let _: DemoRecordingResult = try await r.stop() }
    }

    func testOrderingTheWindowOutIsTheSameAsClosingIt() async throws {
        let w = window(Swatch(Self.red)), r = try recorder()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        w.orderOut(nil)
        try await waitForFailure(r)
        await assertThrows(.windowClosed) { let _: DemoRecordingResult = try await r.stop() }
        XCTAssertEqual(try files(), [])
    }

    func testAWindowThatIsNotOnScreenIsRefused() async throws {
        let w = window(Swatch(Self.red), order: false), r = try recorder()
        await assertThrows(.windowNotVisible) { try await r.start(window: w, options: DemoRecordingOptions(url: self.url())) }
        await assertThrows(.windowNotVisible) { let _: Shot = try await r.snapshot(window: w, to: self.url("a.png")) }
        XCTAssertEqual(try files(), [])
    }

    func testTheTimeLimitIsAnErrorNotAShortMovie() async throws {
        let w = window(Swatch(Self.red)), r = try recorder(maxDuration: 0.5)
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await waitForFailure(r)
        XCTAssertEqual(try files(), [])
        await assertThrows(.timeLimit(seconds: 0.5)) { let _: DemoRecordingResult = try await r.stop() }
        XCTAssertEqual(r.status.state, .idle)
        XCTAssertEqual(DemoRecorder.maxDuration, 900)
    }

    func testCancellingTheTaskThatStartsLeavesNothing() async throws {
        let w = window(Swatch(Self.red)), r = try recorder(), to = url()
        let task = Task { try await r.start(window: w, options: DemoRecordingOptions(url: to)) }
        task.cancel()
        do {
            try await task.value
            XCTFail("a cancelled start succeeded")
        } catch { XCTAssertTrue(error is CancellationError, "\(error)") }
        XCTAssertEqual(r.status.state, .idle)
        XCTAssertEqual(try files(), [])
    }

    func testDroppingTheRecorderLeavesNothing() async throws {
        let w = window(Swatch(Self.red))
        var r: DemoRecorder? = try recorder()
        weak let gone = r
        try await r?.start(window: w, options: DemoRecordingOptions(url: url()))
        XCTAssertEqual(try files().count, 1, "the partial file")
        r = nil
        XCTAssertNil(gone)
        let end = Date().addingTimeInterval(10)
        while try !files().isEmpty, Date() < end { try await Task.sleep(for: .milliseconds(10)) }
        XCTAssertEqual(try files(), [])
    }

    // MARK: - ScreenCaptureKit

    /// The window server's pictures need a window that is really there, so these lie below the desktop picture, where the
    /// person at the machine does not see them.
    private func hiddenWindow(_ color: NSColor, _ frame: CGRect) -> NSWindow {
        let w = window(Swatch(color), frame.size, at: frame.origin, order: false)
        w.alphaValue = 1
        w.level = NSWindow.Level(rawValue: Int(CGWindowLevelForKey(.desktopWindow)) - 1)
        return w
    }

    /// Never the fallback in its place: that would pass without ScreenCaptureKit having done anything.
    private func screenRecorder(patience: Double = 10, misplaced: @escaping DemoRecorder.Misplaced = DemoStage.misplaced) throws -> DemoRecorder {
        guard DemoRecorder.preferredBackend == .screenCaptureKit, !NSScreen.screens.isEmpty else {
            throw XCTSkip("no screen, or a macOS before 14.4: the ScreenCaptureKit backend was NOT tested")
        }
        return DemoRecorder(backend: .screenCaptureKit, patience: patience, misplaced: misplaced)
    }

    /// Windows on windows on the window, opened and closed while recording, are in the movie; another window of the same
    /// app that lies over it is not, and neither is the desktop.
    func testScreenCaptureHoldsTheWindowAndItsDescendantsOnly() async throws {
        let r = try screenRecorder(), at = CGPoint(x: 100, y: 100)
        let w = hiddenWindow(Self.red, CGRect(x: at.x, y: at.y, width: 400, height: 300))
        let child = hiddenWindow(Self.green, CGRect(x: at.x + 50, y: at.y + 50, width: 200, height: 200))
        let grandchild = hiddenWindow(Self.blue, CGRect(x: at.x + 200, y: at.y + 200, width: 150, height: 60))
        let stranger = hiddenWindow(NSColor(srgbRed: 1, green: 1, blue: 0, alpha: 1), CGRect(x: at.x + 300, y: at.y, width: 200, height: 80))
        w.orderFrontRegardless()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .milliseconds(500))
        stranger.orderFrontRegardless()
        w.addChildWindow(child, ordered: .above)
        child.addChildWindow(grandchild, ordered: .above)
        try await Task.sleep(for: .milliseconds(900))
        child.removeChildWindow(grandchild)
        grandchild.orderOut(nil)
        w.removeChildWindow(child)
        child.orderOut(nil)
        try await Task.sleep(for: .milliseconds(900))
        let result: DemoRecordingResult = try await r.stop()
        XCTAssertEqual(result.backend, .screenCaptureKit)
        XCTAssertFalse(result.blank)
        // In the window's corner, on the child, on the grandchild beyond the child's edge, and where the stranger lies.
        let movie = try await read(result.url, at: [CGPoint(x: 0.03, y: 0.03), CGPoint(x: 0.25, y: 0.6), CGPoint(x: 0.8, y: 0.25), CGPoint(x: 0.9, y: 0.9)])
        try check(result, movie, fps: 30)
        XCTAssertEqual([result.width, result.height], [Int(400 * w.backingScaleFactor), Int(300 * w.backingScaleFactor)])
        let plain = [Self.red, Self.red, Self.red, Self.red], open = [Self.red, Self.green, Self.blue, Self.red]
        func like(_ frame: [SIMD3<Int>], _ want: [NSColor]) -> Bool { zip(frame, want).allSatisfy { near($0, $1) } }
        XCTAssertTrue(like(movie.pixels.first!, plain), "\(movie.pixels.first!)")
        XCTAssertGreaterThan(movie.pixels.filter { like($0, open) }.count, 5, "the descendants are missing")
        XCTAssertTrue(like(movie.pixels.last!, plain), "\(movie.pixels.last!)")
        XCTAssertTrue(movie.pixels.allSatisfy { near($0[3], Self.red) }, "the other window is in the movie")
    }

    func testScreenCaptureLetterboxesAndPhotographs() async throws {
        let r = try screenRecorder(), w = hiddenWindow(Self.red, CGRect(x: 100, y: 100, width: 320, height: 200))
        w.orderFrontRegardless()
        try await Task.sleep(for: .milliseconds(100))
        let shot: Shot = try await r.snapshot(window: w, to: url("shot.png"))
        XCTAssertEqual(shot.backend, .screenCaptureKit)
        let png = try Picture(url("shot.png"))
        XCTAssertEqual([png.width, png.height], [shot.width, shot.height])
        XCTAssertTrue(near(png[png.width / 2, png.height / 2], Self.red, 8), "\(png[png.width / 2, png.height / 2])")
        try FileManager.default.removeItem(at: url("shot.png"))

        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        for i in 0..<10 {
            w.setContentSize(CGSize(width: 320 + i * 7, height: 200 - i * 3))
            try await Task.sleep(for: .milliseconds(20))
        }
        w.setFrame(CGRect(x: 100, y: 100, width: 640, height: 100), display: true)
        try await Task.sleep(for: .milliseconds(1200))
        let result: DemoRecordingResult = try await r.stop()
        let movie = try await read(result.url, at: [CGPoint(x: 0.5, y: 0.5), CGPoint(x: 0.03, y: 0.5), CGPoint(x: 0.5, y: 0.05), CGPoint(x: 0.5, y: 0.95)])
        try check(result, movie, fps: 30)
        XCTAssertEqual(result.width, Int(320 * w.backingScaleFactor), "the starting size")
        let last = movie.pixels.last!
        XCTAssertTrue(near(last[0], Self.red) && near(last[1], Self.red), "\(last)")
        for bar in last[2...] { XCTAssertTrue(bar.max() - bar.min() < 24, "the bars are grey: \(last)") }
    }

    func testScreenCaptureEndsWithTheWindow() async throws {
        let r = try screenRecorder(), w = hiddenWindow(Self.red, CGRect(x: 100, y: 100, width: 320, height: 200))
        w.orderFrontRegardless()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        w.close()
        await assertThrows(.windowClosed) { let _: DemoRecordingResult = try await r.stop() }
        XCTAssertEqual(try files(), [])
    }

    func testTheDefaultNeedsNoPermission() async throws {
        if #available(macOS 14.4, *) {
            XCTAssertEqual(DemoRecorder.preferredBackend, .screenCaptureKit)
        } else {
            XCTAssertEqual(DemoRecorder.preferredBackend, .inProcess)
        }
        XCTAssertEqual(DemoRecorderBackend.screenCaptureKit.rawValue, "screencapturekit")
        XCTAssertEqual(DemoRecorderBackend.inProcess.rawValue, "in-process")
    }

    // MARK: - A take that is not one

    func testABlankRecordingSaysSo() async throws {
        let r = try screenRecorder(), w = window(Swatch(Self.red)) // transparent to the window server
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .milliseconds(200))
        let result: DemoRecordingResult = try await r.stop()
        try check(result, try await read(result.url), fps: 30)
        XCTAssertTrue(result.blank)
        XCTAssertEqual(result.problem, "every frame is blank")
        try FileManager.default.removeItem(at: result.url)
        await assertThrows(.unavailable("the picture came out blank")) { let _: Shot = try await r.snapshot(window: w, to: self.url("a.png")) }
        // The drawing backend knows beforehand.
        let drawing = DemoRecorder(backend: .inProcess, opacity: { _ in 0 })
        await assertThrows(.unavailable("the window has nothing to draw")) {
            try await drawing.start(window: w, options: DemoRecordingOptions(url: self.url()))
        }
        XCTAssertEqual(try files(), [])
    }

    private func assertBreaksOff(_ r: DemoRecorder, about: String, from: ClosedRange<Double>, file: StaticString = #filePath, line: UInt = #line) async throws {
        try await waitForFailure(r)
        let said = try XCTUnwrap(r.status.failure, file: file, line: line)
        XCTAssertTrue(said.contains(about), said, file: file, line: line)
        let second = said.firstMatch(of: /from ([0-9.]+) s on/).flatMap { Double($0.1) }
        XCTAssertTrue(second.map(from.contains) == true, said, file: file, line: line)
        do { let _: DemoRecordingResult = try await r.stop(); XCTFail("a good take", file: file, line: line) } catch {
            XCTAssertEqual(error.localizedDescription, said, file: file, line: line)
        }
        XCTAssertEqual(try files(), [], file: file, line: line)
    }

    /// A take that was good for a second and then blank had the right length, no drops, and passed.
    func testAPictureThatGoesBlankEndsTheTake() async throws {
        let r = try screenRecorder(patience: 0.5), w = hiddenWindow(Self.red, CGRect(x: 100, y: 100, width: 320, height: 200))
        w.orderFrontRegardless()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .seconds(1))
        w.alphaValue = 0
        try await assertBreaksOff(r, about: "the picture is blank", from: 0.8...4)
    }

    func testAShortBlankIsNotTheEndOfATake() async throws {
        let r = try screenRecorder(patience: 3), w = hiddenWindow(Self.red, CGRect(x: 100, y: 100, width: 320, height: 200))
        w.orderFrontRegardless()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        for alpha in [0.0, 1, 0, 1] {
            w.alphaValue = alpha
            try await Task.sleep(for: .milliseconds(200))
        }
        let result: DemoRecordingResult = try await r.stop()
        XCTAssertFalse(result.blank)
        if result.dropped * 10 <= result.frames { XCTAssertNil(result.problem) } // else this machine stalled
    }

    func testAPictureThatStopsComingEndsTheTake() async throws {
        guard MTLCreateSystemDefaultDevice() != nil else { throw XCTSkip("no Metal device: the recorder was NOT tested") }
        let w = window(Swatch(Self.green)), r = DemoRecorder(backend: .inProcess, patience: 0.5, opacity: { _ in 1 })
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        blockMainThread(for: 1.5)
        try await assertBreaksOff(r, about: "no new picture", from: 0...2)
    }

    /// Stage Manager's strip and another Space: AppKit still says the window is where it was.
    func testAWindowTheServerShowsElsewhereEndsTheTake() async throws {
        let gone = DemoCounter(), why = "the window is shown 124x132 at 15,673"
        let r = try screenRecorder(patience: 0.5, misplaced: { _, _ in gone.value > 0 ? why : nil })
        let w = hiddenWindow(Self.red, CGRect(x: 100, y: 100, width: 320, height: 200))
        w.orderFrontRegardless()
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .milliseconds(700))
        gone.add(1)
        try await assertBreaksOff(r, about: why, from: 0.5...4)
        await assertThrows(.unavailable(why)) { let _: Shot = try await r.snapshot(window: w, to: self.url("a.png")) }
        await assertThrows(.unavailable(why)) { try await r.start(window: w, options: DemoRecordingOptions(url: self.url())) }
        XCTAssertEqual(try files(), [])
    }

    func testWhereTheWindowServerHasTheWindow() async throws {
        let frame = CGRect(x: 200, y: 100, width: 1280, height: 820)
        XCTAssertNil(DemoStage.misplaced(shown: frame.offsetBy(dx: 1, dy: 0), onScreen: true, frame: frame))
        XCTAssertNotNil(DemoStage.misplaced(shown: frame, onScreen: false, frame: frame))
        let strip = DemoStage.misplaced(shown: CGRect(x: 15, y: 673, width: 124, height: 132), onScreen: true, frame: frame)
        XCTAssertEqual(strip?.contains("124x132 at 15,673 instead of 1280x820 at 200,100"), true, strip ?? "nil")
        // The real question, about a real window.
        let w = hiddenWindow(Self.red, CGRect(x: 100, y: 100, width: 320, height: 200))
        w.orderFrontRegardless()
        let number = CGWindowID(w.windowNumber), real = DemoStage.global(w.frame)
        // The server learns of both a moment later.
        func settles(_ there: Bool) async throws -> Bool {
            let end = Date().addingTimeInterval(5)
            while (DemoStage.misplaced(number, real) == nil) != there, Date() < end { try await Task.sleep(for: .milliseconds(20)) }
            return (DemoStage.misplaced(number, real) == nil) == there
        }
        let shown = try await settles(true)
        XCTAssertTrue(shown)
        XCTAssertNotNil(DemoStage.misplaced(number, real.offsetBy(dx: 50, dy: 0)))
        w.orderOut(nil)
        let gone = try await settles(false)
        XCTAssertTrue(gone)
    }

    /// Any other policy lets macOS hand it the front, with the keyboard, when the app in front goes away.
    func testADemoNeverTakesTheFrontByItself() {
        let before = NSApp.activationPolicy()
        defer { NSApp.setActivationPolicy(before) }
        DemoStage.begin()
        XCTAssertEqual(NSApp.activationPolicy(), .prohibited)
    }

    /// Without this Stage Manager puts the window into its strip as soon as another app comes to the front.
    func testADemoWindowStaysOnEveryStageAndSpaceBehindOtherApps() {
        defer { DemoRegistry.current = nil }
        func made(_ style: NSWindow.StyleMask) -> NSWindow {
            let w = NSWindow(contentRect: CGRect(x: 80, y: 80, width: 300, height: 200), styleMask: style, backing: .buffered, defer: false)
            w.isReleasedWhenClosed = false
            windows.append(w)
            w.contentView?.addSubview(DemoProbeView())
            return w
        }
        XCTAssertFalse(made([.titled, .closable]).collectionBehavior.contains(.canJoinAllApplications), "not a demo")
        DemoRegistry.current = DemoRegistry()
        let w = made([.titled, .closable])
        XCTAssertTrue(w.collectionBehavior.isSuperset(of: [.canJoinAllSpaces, .canJoinAllApplications, .fullScreenAuxiliary, .stationary]))
        XCTAssertFalse(w.canHide)
        XCTAssertEqual(w.level, DemoStage.level(active: NSApp.isActive))
        XCTAssertLessThan(DemoStage.level(active: false).rawValue, NSWindow.Level.normal.rawValue)
        XCTAssertEqual(DemoStage.level(active: true), .normal)
        XCTAssertFalse(made([.titled]).collectionBehavior.contains(.canJoinAllApplications), "a sheet follows its parent")
    }

    func testATakeThatLostMostOfItsFramesSaysSo() {
        func take(_ dropped: Int, blank: Bool = false) -> DemoRecordingResult {
            DemoRecordingResult(url: url(), duration: 5, frames: 150, dropped: dropped, width: 2, height: 2, backend: .inProcess,
                                mainThreadMean: 0, mainThreadMax: 0, blank: blank)
        }
        XCTAssertNil(take(15).problem)
        XCTAssertEqual(take(16).problem, "16 of 150 frames were dropped, so it does not move smoothly")
        XCTAssertEqual(take(0, blank: true).problem, "every frame is blank")
        var short = take(0)
        short.atLeast = 5
        XCTAssertNil(short.problem)
        short.atLeast = 5.1
        XCTAssertEqual(short.problem, "it is 5.0 s of a play of at least 5.1 s")
    }

    /// Judged before it is named: a take nobody should show never takes the place of an earlier good one.
    func testAPoorTakeLeavesTheEarlierOne() async throws {
        let earlier = Data("the good take".utf8), w = window(Swatch(Self.green))
        try earlier.write(to: url())
        func record(blocked: Double = 0) async throws -> DemoRecorder {
            let r = try recorder()
            try await r.start(window: w, options: DemoRecordingOptions(url: url()))
            if blocked > 0 { blockMainThread(for: blocked) } else { try await Task.sleep(for: .milliseconds(200)) }
            return r
        }
        func assertKept(_ why: String, line: UInt = #line) throws {
            XCTAssertEqual(try files(), ["incomplete-take.mp4", "take.mp4"], why, line: line)
            XCTAssertEqual(try Data(contentsOf: url()), earlier, why, line: line)
            try FileManager.default.removeItem(at: url("incomplete-take.mp4"))
        }
        let stuttering = try await record(blocked: 1)
        do { let _: DemoCaptureResult = try await stuttering.stop(partial: false, atLeast: 0); XCTFail("a good take") } catch {
            XCTAssertTrue(error.localizedDescription.contains("dropped"), error.localizedDescription)
            XCTAssertTrue(error.localizedDescription.contains("incomplete-take.mp4"), error.localizedDescription)
        }
        try assertKept("it stutters")

        let short = try await record()
        do { let _: DemoCaptureResult = try await short.stop(partial: false, atLeast: 60); XCTFail("a good take") } catch {
            XCTAssertTrue(error.localizedDescription.contains("incomplete-take.mp4"), error.localizedDescription)
        }
        try assertKept("it is too short")

        let broken: DemoCaptureResult = try await record().stop(partial: true, atLeast: 60)
        XCTAssertEqual(broken.url.lastPathComponent, "incomplete-take.mp4")
        try assertKept("the play broke off")
    }

    // MARK: - Geometry

    func testTheCanvasIsEvenAndWithinTheEncoderLimit() throws {
        let limit = CGSize(width: 4096, height: 2304)
        let plain = try XCTUnwrap(DemoCanvas(size: CGSize(width: 1200, height: 800), scale: 2, background: .black, limit: limit))
        XCTAssertEqual([plain.width, plain.height], [2400, 1600])
        XCTAssertTrue(plain.place(CGRect(x: -7, y: 9, width: 1200, height: 800)) == (2, 0, 0), "pixel for pixel")
        let odd = try XCTUnwrap(DemoCanvas(size: CGSize(width: 301, height: 151), scale: 1, background: .black, limit: limit))
        XCTAssertEqual([odd.width, odd.height], [302, 152])
        XCTAssertEqual(odd.place(CGRect(x: 0, y: 0, width: 301, height: 151)).scale, 1)
        for size in [CGSize(width: 2880, height: 1620), CGSize(width: 1000, height: 2000), CGSize(width: 9000, height: 10)] {
            let c = try XCTUnwrap(DemoCanvas(size: size, scale: 2, background: .black, limit: limit))
            XCTAssertLessThanOrEqual(max(c.width, c.height), 4096)
            XCTAssertLessThanOrEqual(min(c.width, c.height), 2304)
            XCTAssertEqual(c.width % 2 + c.height % 2, 0)
        }
        for bad in [CGSize.zero, CGSize(width: -5, height: 10), CGSize(width: CGFloat.nan, height: 10), CGSize(width: CGFloat.infinity, height: 10)] {
            XCTAssertNil(DemoCanvas(size: bad, scale: 2, background: .black, limit: limit))
        }
        XCTAssertNil(DemoCanvas(size: CGSize(width: 10, height: 10), scale: 0, background: .black, limit: limit))
    }

    func testThePictureGrowsToHoldWhatSticksOutButNotAStray() {
        let main = CGRect(x: 100, y: 100, width: 400, height: 300)
        XCTAssertEqual(DemoScene.content(main: main, bodies: [main, CGRect(x: 200, y: 200, width: 50, height: 50)]), main)
        XCTAssertEqual(DemoScene.content(main: main, bodies: [CGRect(x: 450, y: 350, width: 100, height: 100)]),
                       CGRect(x: 100, y: 100, width: 450, height: 350))
        XCTAssertEqual(DemoScene.content(main: main, bodies: [CGRect(x: 9000, y: 100, width: 100, height: 100)]), main)
        XCTAssertEqual(DemoScene.content(main: main, bodies: [CGRect(x: 0, y: 0, width: 90000, height: 90000)]),
                       CGRect(x: 0, y: 0, width: 700, height: 550))
    }

    func testAPopoverBeyondTheEdgeIsShownWholeOverANeutralGround() async throws {
        let w = window(Swatch(Self.red), CGSize(width: 300, height: 200)), r = try recorder()
        let child = window(Swatch(Self.blue), CGSize(width: 100, height: 60), at: CGPoint(x: w.frame.maxX - 40, y: w.frame.minY + 20))
        w.addChildWindow(child, ordered: .above)
        try await r.start(window: w, options: DemoRecordingOptions(url: url()))
        try await Task.sleep(for: .milliseconds(300))
        let result: DemoRecordingResult = try await r.stop()
        // 360 points wide in a 300 point picture: the child ends at the right edge, the bars are above and below.
        let movie = try await read(result.url, at: [CGPoint(x: 0.95, y: 0.7), CGPoint(x: 0.95, y: 0.2), CGPoint(x: 0.4, y: 0.5)])
        try check(result, movie, fps: 30)
        let last = movie.pixels.last!
        XCTAssertTrue(near(last[0], Self.blue), "\(last)")
        XCTAssertTrue(near(last[2], Self.red), "\(last)")
        XCTAssertFalse(near(last[1], Self.red) || near(last[1], Self.blue), "neutral beside the window: \(last)")
        XCTAssertLessThan(last[1].max() - last[1].min(), 24, "grey: \(last[1])")
    }
}
#endif
