#if !MAC_APP_STORE
import AppKit
import AVFoundation
import CoreGraphics

/// What to record and where it goes. The file replaces an earlier take of the same name only once it is complete.
struct DemoRecordingOptions: Sendable {
    enum Codec: String, Sendable, CaseIterable { case h264, hevc }

    var url: URL
    var fps = 30
    var codec = Codec.h264
}

/// How the pictures were taken; the raw value is what the control protocol reports.
enum DemoRecorderBackend: String, Sendable {
    case screenCaptureKit = "screencapturekit"
    case inProcess = "in-process"
}

/// A finished recording. There is no such value for one that broke off: `DemoRecorder.stop` throws instead.
struct DemoRecordingResult: Sendable {
    let url: URL
    /// Seconds; exactly `frames` divided by the frame rate.
    let duration: Double
    let frames: Int
    /// Frames of the file that repeat an earlier picture because no new one was taken in time. A window that simply did
    /// not change drops nothing.
    let dropped: Int
    let width: Int
    let height: Int
    let backend: DemoRecorderBackend
    /// Main-thread wall time of one capture, in milliseconds.
    let mainThreadMean: Double
    let mainThreadMax: Double
    /// No picture of the recording held anything but its background.
    let blank: Bool
    /// The seconds a whole take has, when whoever asked knows.
    var atLeast = 0.0

    /// Why this file must not pass for a good take, in words for the person who asked for it. Nil when it is one.
    /// vani-demo holds a take to the same tenth (failDropped in cmd/vani-demo/play.go) and warns well below it.
    var problem: String? {
        if blank { return "every frame is blank" }
        if dropped * 10 > frames { return "\(dropped) of \(frames) frames were dropped, so it does not move smoothly" }
        if duration < atLeast { return String(format: "it is %.1f s of a play of at least %.1f s", duration, atLeast) }
        return nil
    }
}

enum DemoRecorderError: Error, LocalizedError, Equatable {
    case badOptions(String)
    case busy(String)
    case notRecording
    case windowNotVisible
    case windowClosed
    case timeLimit(seconds: Double)
    case unwritable(String)
    case unavailable(String)
    case encoder(String)
    case captureStopped(String)
    /// It shows nothing for a while, or stutters. One found while recording ends it at once and leaves no file; one found
    /// by `stop` is in the file, which is kept as `incomplete-NAME`.
    case poorTake(String)

    var errorDescription: String? {
        switch self {
        case .badOptions(let why): "The recording cannot start: \(why)."
        case .busy(let what): "The recorder is busy: \(what)."
        case .notRecording: "Nothing is being recorded."
        case .windowNotVisible: "The window is not on screen, so there is nothing to record."
        case .windowClosed: "The window went away during the recording, so the recording was thrown away."
        case .timeLimit(let s): "The recording passed its limit of \(Int(s.rounded())) seconds and was thrown away."
        case .unwritable(let why): "The file cannot be written: \(why)."
        case .unavailable(let why): "The window cannot be drawn: \(why)."
        case .encoder(let why): "The video encoder failed: \(why)."
        case .captureStopped(let why): "Screen capture stopped: \(why)."
        case .poorTake(let why): "The recording is not usable: \(why)."
        }
    }
}

/// Records one window of this app, with its sheets, popovers and panels, to a constant frame rate .mp4.
///
/// It neither has nor asks for the screen recording permission: ScreenCaptureKit gives an app its own windows without
/// one (DemoRecorderScreenCapture.swift). Where it does not, the app draws its windows itself, less faithfully
/// (DemoRecorderLayers.swift says how, and what that cannot show); the result names the backend that was used.
@MainActor
final class DemoRecorder {
    enum State: String, Sendable { case idle, starting, recording, stopping, failed }

    struct Status: Sendable {
        var state = State.idle
        var url: URL?
        var backend: DemoRecorderBackend?
        var elapsed = 0.0
        var frames = 0
        var dropped = 0
        /// Why the last recording was thrown away; `stop` throws the same error.
        var failure: String?
    }

    static let maxDuration = 15.0 * 60
    typealias Misplaced = @Sendable (CGWindowID, CGRect) -> String?

    static var preferredBackend: DemoRecorderBackend {
        if #available(macOS 14.4, *) { .screenCaptureKit } else { .inProcess }
    }

    private let forced: DemoRecorderBackend?
    private let limit: Double
    private let opacity: (NSWindow) -> CGFloat
    private let patience: Double
    private let misplaced: Misplaced
    private var state = State.idle
    private var session: Session?
    private var failure: DemoRecorderError?

    /// `backend` overrides the choice, and then there is no falling back to the other one. `opacity` is how opaque a
    /// window counts as for the in-process backend: tests record windows that are transparent to the person at the machine.
    /// `patience` is how many seconds the picture may be blank, frozen or of the wrong place before the recording is
    /// given up; `misplaced` says why a window is not where it should be.
    init(backend: DemoRecorderBackend? = nil, maxDuration: Double = DemoRecorder.maxDuration, patience: Double = 0.5,
         opacity: @escaping (NSWindow) -> CGFloat = { $0.alphaValue }, misplaced: @escaping Misplaced = DemoStage.misplaced) {
        self.patience = patience
        self.misplaced = misplaced
        forced = backend
        limit = min(maxDuration, Self.maxDuration)
        self.opacity = opacity
    }

    var status: Status {
        var s = Status(state: state, url: session?.options.url, backend: session?.backend, failure: failure?.errorDescription)
        if let progress = session?.writer.progress {
            s.frames = progress.frames
            s.dropped = progress.dropped
            s.elapsed = Double(progress.frames) / Double(session?.options.fps ?? 1)
        }
        return s
    }

    /// Returns once the first picture is in the file.
    func start(window: NSWindow, options: DemoRecordingOptions) async throws {
        guard state == .idle || state == .failed else { throw DemoRecorderError.busy("a recording is \(state.rawValue)") }
        try Task.checkCancellation()
        guard (1...60).contains(options.fps) else { throw DemoRecorderError.badOptions("\(options.fps) frames a second is outside 1 to 60") }
        guard options.url.isFileURL, options.url.pathExtension.lowercased() == "mp4" else {
            throw DemoRecorderError.badOptions("\(options.url.lastPathComponent) is not an .mp4 file")
        }
        guard limit > 0 else { throw DemoRecorderError.badOptions("the time limit is not positive") }
        guard window.isVisible else { throw DemoRecorderError.windowNotVisible }
        let backend = try chosenBackend()
        let largest = options.codec == .hevc ? CGSize(width: 8192, height: 4320) : CGSize(width: 4096, height: 2304)
        guard let canvas = DemoCanvas(size: window.frame.size, scale: window.backingScaleFactor,
                                      background: DemoCanvas.neutral(for: window), limit: largest)
        else { throw DemoRecorderError.badOptions("the window has no size") }

        failure = nil
        state = .starting
        do {
            if backend == .screenCaptureKit { try await inPlace(window) }
            let writer = try DemoMovieWriter(options: options, width: canvas.width, height: canvas.height, ground: canvas.background, maxDuration: limit, patience: patience)
            let session = Session(window: window, options: options, backend: backend, writer: writer)
            self.session = session
            writer.onFailure = { [weak self, weak session] error in
                Task { @MainActor in
                    guard let self, let session, self.session === session else { return }
                    self.fail(error)
                }
            }
            observe(window, session)
            switch backend {
            case .inProcess:
                session.renderer = try DemoSceneRenderer(canvas: canvas)
            case .screenCaptureKit:
                let screen = DemoScreenCapture(writer: writer, canvas: canvas, fps: options.fps)
                session.screen = screen
                do {
                    try await screen.start(window: window)
                } catch where forced == nil && failure == nil {
                    try drawInstead(session, canvas)
                }
            }
            if let failure { throw failure }
            capture(session)
            let timer = Timer(timeInterval: 1 / Double(options.fps), repeats: true) { [weak self, weak session] timer in
                let live = MainActor.assumeIsolated {
                    guard let self, let session, self.session === session else { return false }
                    self.capture(session)
                    return true
                }
                if !live { timer.invalidate() }
            }
            // The common modes, so that a drag or an open menu does not freeze the recording.
            RunLoop.main.add(timer, forMode: .common)
            session.timer = timer
            let started = ContinuousClock.now, deadline = started + .seconds(15)
            while writer.progress.frames == 0 {
                if let failure { throw failure }
                // The window server sends the first picture at once or, for a window it does not show, never.
                if session.screen != nil, forced == nil, ContinuousClock.now > started + .seconds(5) { try drawInstead(session, canvas) }
                if ContinuousClock.now > deadline { throw DemoRecorderError.unavailable("no picture came within 15 seconds") }
                try await Task.sleep(for: .milliseconds(4))
            }
            if let failure { throw failure }
            state = .recording
        } catch {
            session?.end()
            session = nil
            failure = nil
            state = .idle
            throw error
        }
    }

    /// Finishes the file. Throws, and leaves no file, when the recording broke off or could not be completed. A take that
    /// is `partial`, or has a `problem`, is judged before it is named: it becomes `incomplete-NAME`, and an earlier take
    /// of the name stays.
    func stop(partial: Bool = false, atLeast: Double = 0) async throws -> DemoRecordingResult {
        if state == .failed {
            let error = failure ?? .notRecording
            failure = nil
            state = .idle
            throw error
        }
        guard state == .recording, let session else {
            throw state == .idle ? DemoRecorderError.notRecording : DemoRecorderError.busy("a recording is \(state.rawValue)")
        }
        state = .stopping
        defer {
            session.end()
            self.session = nil
            failure = nil
            state = .idle
        }
        session.stopCapturing()
        let (fps, width, height, backend, cost) = (session.options.fps, session.writer.width, session.writer.height, session.backend, session.cost)
        let result = { @Sendable (url: URL, done: DemoMovieWriter.Progress) in
            DemoRecordingResult(url: url, duration: Double(done.frames) / Double(fps), frames: done.frames, dropped: done.dropped,
                                width: width, height: height, backend: backend, mainThreadMean: cost.mean, mainThreadMax: cost.max,
                                blank: done.blank, atLeast: atLeast)
        }
        let asked = session.options.url
        let (url, done) = try await session.writer.finish { !partial && result(asked, $0).problem == nil }
        return result(url, done)
    }

    /// Throws the current recording away and leaves no file. Does nothing when there is none.
    func cancel() {
        guard state == .recording || state == .failed || state == .starting else { return }
        if state == .starting { return fail(.captureStopped("the recording was cancelled")) }
        session?.end()
        session = nil
        failure = nil
        state = .idle
    }

    /// One picture of the window and everything over it, at full size, as a .png. Works during a recording.
    func snapshot(window: NSWindow, to url: URL) async throws -> (width: Int, height: Int, backend: DemoRecorderBackend) {
        guard url.isFileURL, url.pathExtension.lowercased() == "png" else {
            throw DemoRecorderError.badOptions("\(url.lastPathComponent) is not a .png file")
        }
        guard window.isVisible else { throw DemoRecorderError.windowNotVisible }
        let file = try DemoOutputFile(url)
        let backend = try chosenBackend()
        if backend == .screenCaptureKit {
            do { return try await photograph(window, file) } catch let error as DemoRecorderError {
                if case .captureStopped = error, forced == nil { return try await draw(window, file) }
                throw error
            }
        }
        return try await draw(window, file)
    }

    // MARK: -

    private static let checks = DispatchQueue(label: "dev.vbcr.vani.demo.place", qos: .userInitiated)

    /// A window that has just opened or moved needs a moment to get to its place; one that does not get there cannot be
    /// filmed by the window server's picture of that place.
    private func inPlace(_ window: NSWindow) async throws {
        let deadline = ContinuousClock.now + .seconds(3)
        while let why = misplaced(CGWindowID(truncatingIfNeeded: window.windowNumber), DemoStage.global(window.frame)) {
            guard ContinuousClock.now < deadline else { throw DemoRecorderError.unavailable(why) }
            try await Task.sleep(for: .milliseconds(50))
        }
    }

    private static let largestPicture = CGSize(width: 8192, height: 8192)

    private func draw(_ window: NSWindow, _ file: DemoOutputFile) async throws -> (width: Int, height: Int, backend: DemoRecorderBackend) {
        guard let scene = DemoScene(of: window, drawings: DemoLayerDrawings(), opacity: opacity),
              let canvas = DemoCanvas(size: scene.content.size, scale: window.backingScaleFactor,
                                      background: DemoCanvas.neutral(for: window), limit: Self.largestPicture)
        else { throw DemoRecorderError.unavailable("the window has nothing to draw") }
        let renderer = try DemoSceneRenderer(canvas: canvas)
        try await withCheckedThrowingContinuation { (c: CheckedContinuation<Void, any Error>) in
            DemoRenderThread.shared.async {
                renderer.draw(scene) { picture in
                    c.resume(with: Result {
                        let picture = try picture.get()
                        guard DemoPicture.shows(picture, over: canvas.background) else {
                            throw DemoRecorderError.unavailable("the picture came out blank")
                        }
                        try file.writePNG(DemoPicture.image(of: picture))
                    })
                }
                renderer.clear()
            }
        }
        return (canvas.width, canvas.height, .inProcess)
    }

    private func photograph(_ window: NSWindow, _ file: DemoOutputFile) async throws -> (width: Int, height: Int, backend: DemoRecorderBackend) {
        guard let canvas = DemoCanvas(size: DemoScene.content(of: window).size, scale: window.backingScaleFactor,
                                      background: DemoCanvas.neutral(for: window), limit: Self.largestPicture)
        else { throw DemoRecorderError.unavailable("the window has nothing to draw") }
        try await inPlace(window)
        let picture = try await DemoScreenCapture.picture(of: window, canvas: canvas)
        // Taken away while the picture was made, it may be half gone, which does not show as blank.
        if let why = misplaced(CGWindowID(truncatingIfNeeded: window.windowNumber), DemoStage.global(window.frame)) {
            throw DemoRecorderError.unavailable(why)
        }
        guard DemoPicture.shows(picture, over: canvas.background) else {
            throw DemoRecorderError.unavailable("the picture came out blank")
        }
        nonisolated(unsafe) let done = picture // nothing here touches it again
        try await Task.detached(priority: .userInitiated) { try file.writePNG(DemoPicture.image(of: done)) }.value
        return (canvas.width, canvas.height, .screenCaptureKit)
    }

    private func drawInstead(_ session: Session, _ canvas: DemoCanvas) throws {
        session.screen?.stop()
        session.screen = nil
        session.writer.place(nil) // drawn by the app itself, which works wherever the window server has it
        session.renderer = try DemoSceneRenderer(canvas: canvas)
        session.backend = .inProcess
    }

    private func chosenBackend() throws -> DemoRecorderBackend {
        let b = forced ?? Self.preferredBackend
        if b == .screenCaptureKit, Self.preferredBackend != b {
            throw DemoRecorderError.unavailable("ScreenCaptureKit gives an app its own windows only from macOS 14.4 on")
        }
        return b
    }

    private func observe(_ window: NSWindow, _ session: Session) {
        session.observers = [
            NotificationCenter.default.addObserver(forName: NSWindow.willCloseNotification, object: window, queue: nil) { [weak self, weak session] _ in
                MainActor.assumeIsolated {
                    guard let self, let session, self.session === session else { return }
                    self.fail(.windowClosed)
                }
            },
            // Quitting ends the process without another turn of the run loop, so the partial file goes now.
            NotificationCenter.default.addObserver(forName: NSApplication.willTerminateNotification, object: nil, queue: nil) { [weak session] _ in
                MainActor.assumeIsolated { session?.end() }
            },
        ]
    }

    private func fail(_ error: DemoRecorderError) {
        // While stopping, what was asked for has already been captured; the writer reports its own failure to `finish`.
        guard state == .starting || state == .recording, failure == nil else { return }
        failure = error
        session?.end()
        if state == .recording {
            session = nil
            state = .failed
        }
    }

    /// One timer tick: hand the renderer a copy of the windows, or skip when it, or the main thread, is behind.
    private func capture(_ session: Session) {
        guard failure == nil, state == .starting || state == .recording else { return }
        guard let window = session.window, window.isVisible else { return fail(.windowClosed) }
        let begin = CACurrentMediaTime()
        if let screen = session.screen {
            screen.follow(window)
            if session.checking.value == 0, begin >= session.nextCheck {
                session.nextCheck = begin + 0.1
                session.checking.add(1)
                let writer = session.writer, checking = session.checking, misplaced = misplaced
                let number = CGWindowID(truncatingIfNeeded: window.windowNumber), frame = DemoStage.global(window.frame)
                Self.checks.async {
                    writer.place(misplaced(number, frame))
                    checking.add(-1)
                }
            }
            return session.cost.add((CACurrentMediaTime() - begin) * 1000)
        }
        guard let renderer = session.renderer else { return }
        guard begin >= session.nextCapture, session.inFlight.value < Session.maxInFlight else { return }
        guard let scene = DemoScene(of: window, drawings: session.drawings, opacity: opacity) else { return fail(.unavailable("the window has nothing to draw")) }
        let cost = CACurrentMediaTime() - begin
        session.cost.add(cost * 1000)
        // The interface keeps at least half of the main thread even when a capture is slow; the missed frames are
        // counted as dropped.
        session.nextCapture = begin + cost * 2
        let writer = session.writer, inFlight = session.inFlight
        inFlight.add(1)
        DemoRenderThread.shared.async {
            renderer.draw(scene) { picture in
                switch picture {
                case .success(let picture): writer.offer(picture)
                case .failure(let error): writer.fail(error)
                }
                inFlight.add(-1)
            }
        }
    }

    private struct Cost {
        private var total = 0.0, count = 0
        private(set) var max = 0.0
        var mean: Double { count == 0 ? 0 : total / Double(count) }
        mutating func add(_ ms: Double) { total += ms; count += 1; max = Swift.max(max, ms) }
    }

    @MainActor
    private final class Session {
        weak var window: NSWindow?
        let options: DemoRecordingOptions
        var backend: DemoRecorderBackend
        let writer: DemoMovieWriter
        let drawings = DemoLayerDrawings()
        /// Pictures being drawn: one on the thread, one on the GPU, one waiting.
        static let maxInFlight = 3
        let inFlight = DemoCounter()
        var renderer: DemoSceneRenderer?
        var screen: DemoScreenCapture?
        var timer: Timer?
        var observers: [any NSObjectProtocol] = []
        var cost = Cost()
        var nextCapture = 0.0
        /// Questions to the window server about the window's place; one at a time.
        let checking = DemoCounter()
        var nextCheck = 0.0
        /// Keeps App Nap from stretching the timers of an app that is not in front, and the display, without which there
        /// are no pictures, from going to sleep.
        private var activity: (any NSObjectProtocol)?

        init(window: NSWindow, options: DemoRecordingOptions, backend: DemoRecorderBackend, writer: DemoMovieWriter) {
            self.window = window
            self.options = options
            self.backend = backend
            self.writer = writer
            activity = ProcessInfo.processInfo.beginActivity(options: [.userInitiated, .latencyCritical, .idleDisplaySleepDisabled], reason: "Recording a demo")
        }

        func stopCapturing() {
            timer?.invalidate()
            timer = nil
            screen?.stop()
            screen = nil
            if let renderer { DemoRenderThread.shared.async { renderer.clear() } }
            renderer = nil
        }

        /// Ends everything; an unfinished file is removed.
        func end() {
            stopCapturing()
            observers.forEach(NotificationCenter.default.removeObserver)
            observers = []
            if let activity { ProcessInfo.processInfo.endActivity(activity) }
            activity = nil
            writer.discard()
        }
    }
}
#endif
