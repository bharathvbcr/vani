import AppKit
import VaniApplyKit

/// What the control server needs to film the demo window. `DemoRecorder` has this shape: conform it in an
/// extension and return it from `DemoCaptures.make`, and nothing else changes.
@MainActor
protocol DemoCapture: AnyObject {
    var backend: String { get }
    var isRecording: Bool { get }
    /// Why the last recording broke off, until `stop`, which throws the same, or the next `start`.
    var brokenOff: String? { get }
    func start(window: NSWindow, to url: URL, fps: Int, hevc: Bool) async throws
    /// `partial`: the play broke off. `atLeast`: the seconds a whole take of it has. A take that is partial, too short or
    /// not fit to be seen is kept as `incomplete-NAME`, and an earlier good one keeps its name and its place.
    func stop(partial: Bool, atLeast: Double) async throws -> DemoCaptureResult
    func snapshot(window: NSWindow, to url: URL) async throws -> (width: Int, height: Int, backend: String)
}

struct DemoCaptureResult {
    var url: URL
    var duration: Double
    var frames: Int
    var dropped: Int
    var width: Int
    var height: Int
    var backend: String
}

enum DemoCaptures {
    /// Nil when this build has no recorder: record and snapshot then answer `recorder` and say so.
    @MainActor static func make() -> DemoCapture? {
        #if MAC_APP_STORE
        nil
        #else
        DemoRecorder()
        #endif
    }
}
