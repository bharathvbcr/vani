#if !MAC_APP_STORE
import AppKit

/// The recorder as the control server sees it. `DemoCaptures.make` returns one: `{ DemoRecorder() }`.
extension DemoRecorder: DemoCapture {
    var backend: String { (status.backend ?? Self.preferredBackend).rawValue }

    var isRecording: Bool { [.starting, .recording, .stopping].contains(status.state) }

    var brokenOff: String? { status.state == .failed ? status.failure : nil }

    func start(window: NSWindow, to url: URL, fps: Int, hevc: Bool) async throws {
        try await start(window: window, options: DemoRecordingOptions(url: url, fps: fps, codec: hevc ? .hevc : .h264))
    }

    /// Throws for a blank, stuttering or short take too: whoever asked must not take it for a good one. That file is
    /// kept under its other name, and the error names it. A play that broke off was never to be a good one, so its take
    /// comes back as it is.
    func stop(partial: Bool, atLeast: Double) async throws -> DemoCaptureResult {
        let r: DemoRecordingResult = try await stop(partial: partial, atLeast: atLeast)
        if !partial, let problem = r.problem { throw DemoRecorderError.poorTake("\(problem) (\(r.url.path), \(r.backend.rawValue))") }
        return DemoCaptureResult(url: r.url, duration: r.duration, frames: r.frames, dropped: r.dropped,
                                 width: r.width, height: r.height, backend: r.backend.rawValue)
    }

    func snapshot(window: NSWindow, to url: URL) async throws -> (width: Int, height: Int, backend: String) {
        let shot: (width: Int, height: Int, backend: DemoRecorderBackend) = try await snapshot(window: window, to: url)
        return (shot.width, shot.height, shot.backend.rawValue)
    }
}
#endif
