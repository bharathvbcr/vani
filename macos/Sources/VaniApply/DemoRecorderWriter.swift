#if !MAC_APP_STORE
import AVFoundation
import CoreGraphics
import Foundation
import ImageIO
import os
import UniformTypeIdentifiers

/// A count shared between the main thread and the render queue.
final class DemoCounter: Sendable {
    private let lock = OSAllocatedUnfairLock(initialState: 0)
    var value: Int { lock.withLock { $0 } }
    func add(_ n: Int) { lock.withLock { $0 += n } }
}

/// An output file that appears under its name only when it is complete: written in a hidden folder beside it, then
/// renamed over it. A folder, because AVAssetWriter puts files of its own next to the one it writes and leaves them
/// there when it is cancelled. Its name is fixed, so what a crash leaves behind is replaced by the next take.
struct DemoOutputFile: Sendable {
    let url: URL
    let partial: URL
    private let folder: URL

    init(_ url: URL) throws {
        self.url = url.standardizedFileURL
        let dir = self.url.deletingLastPathComponent(), fm = FileManager.default
        folder = dir.appendingPathComponent(".partial-" + self.url.lastPathComponent, isDirectory: true)
        partial = folder.appendingPathComponent(self.url.lastPathComponent)
        var isDir: ObjCBool = false
        guard fm.fileExists(atPath: dir.path, isDirectory: &isDir), isDir.boolValue else {
            throw DemoRecorderError.unwritable("the folder \(dir.lastPathComponent) does not exist")
        }
        guard fm.isWritableFile(atPath: dir.path) else {
            throw DemoRecorderError.unwritable("the folder \(dir.lastPathComponent) is read-only")
        }
        if fm.fileExists(atPath: self.url.path, isDirectory: &isDir), isDir.boolValue {
            throw DemoRecorderError.unwritable("\(self.url.lastPathComponent) is a folder")
        }
    }

    /// An empty folder to write in, whatever was there before.
    func prepare() throws {
        removePartial()
        do {
            try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
        } catch {
            throw DemoRecorderError.unwritable(error.localizedDescription)
        }
    }

    func removePartial() { try? FileManager.default.removeItem(at: folder) }

    /// Gives the file its name, or `incomplete-` and its name when it is not one anybody should show.
    @discardableResult
    func commit(good: Bool = true) throws -> URL {
        defer { removePartial() }
        let to = good ? url : url.deletingLastPathComponent().appendingPathComponent("incomplete-" + url.lastPathComponent)
        guard rename(partial.path, to.path) == 0 else {
            throw DemoRecorderError.unwritable("\(to.lastPathComponent): \(String(cString: strerror(errno)))")
        }
        return to
    }

    func writePNG(_ image: CGImage) throws {
        try prepare()
        guard let to = CGImageDestinationCreateWithURL(partial as CFURL, UTType.png.identifier as CFString, 1, nil) else {
            removePartial()
            throw DemoRecorderError.unwritable("the picture could not be created")
        }
        CGImageDestinationAddImage(to, image, nil)
        guard CGImageDestinationFinalize(to) else {
            removePartial()
            throw DemoRecorderError.unwritable("the picture could not be written")
        }
        try commit()
    }
}

enum DemoPicture {
    /// Whether anything is in the picture besides the ground colour and black, which is what a capture that sees no
    /// window gives. A coarse grid of points: windows are large.
    static func shows(_ buffer: CVPixelBuffer, over ground: CGColor) -> Bool {
        guard CVPixelBufferLockBaseAddress(buffer, .readOnly) == kCVReturnSuccess else { return false }
        defer { CVPixelBufferUnlockBaseAddress(buffer, .readOnly) }
        guard let base = CVPixelBufferGetBaseAddress(buffer), let c = ground.components, c.count >= 3 else { return false }
        let bytes = base.assumingMemoryBound(to: UInt8.self), row = CVPixelBufferGetBytesPerRow(buffer)
        let w = CVPixelBufferGetWidth(buffer), h = CVPixelBufferGetHeight(buffer), n = 48
        let want = [c[2], c[1], c[0]].map { Int(($0 * 255).rounded()) } // the buffer is BGRA
        for y in 0..<n {
            for x in 0..<n {
                let p = bytes + (y * 2 + 1) * h / (2 * n) * row + (x * 2 + 1) * w / (2 * n) * 4
                let near = { (i: Int, v: Int) in abs(Int(p[i]) - v) <= 3 }
                if !(0..<3).allSatisfy({ near($0, want[$0]) }), !(0..<3).allSatisfy({ near($0, 0) }) { return true }
            }
        }
        return false
    }

    static func image(of buffer: CVPixelBuffer) throws -> CGImage {
        CVPixelBufferLockBaseAddress(buffer, .readOnly)
        defer { CVPixelBufferUnlockBaseAddress(buffer, .readOnly) }
        guard let space = CGColorSpace(name: CGColorSpace.sRGB),
              let c = CGContext(data: CVPixelBufferGetBaseAddress(buffer), width: CVPixelBufferGetWidth(buffer), height: CVPixelBufferGetHeight(buffer),
                                bitsPerComponent: 8, bytesPerRow: CVPixelBufferGetBytesPerRow(buffer), space: space,
                                bitmapInfo: CGImageAlphaInfo.noneSkipFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue),
              let image = c.makeImage()
        else { throw DemoRecorderError.unavailable("the picture could not be read back") }
        return image
    }
}

/// Writes pictures that arrive whenever they arrive as a constant frame rate movie. Its own clock decides when a frame
/// is due and repeats the last picture for it, so a window that never changes, or an app that stalls, still gives a
/// file as long as the recording was. Everything mutable is confined to `queue`.
final class DemoMovieWriter: @unchecked Sendable {
    struct Progress: Sendable { var frames = 0, dropped = 0, blank = true }

    let width: Int, height: Int
    /// Called once, on the writer's queue. Set before the first picture is offered.
    var onFailure: (@Sendable (DemoRecorderError) -> Void)?

    /// Frames the encoder may be behind before the recording counts as broken.
    private static let maxBacklogSeconds = 10.0

    private let file: DemoOutputFile
    private let ground: CGColor
    private let fps: Int, maxFrames: Int, limit: Double
    /// Seconds of nothing to film that a take survives.
    private let patience: Double
    private let writer: AVAssetWriter
    private let input: AVAssetWriterInput
    private let adaptor: AVAssetWriterInputPixelBufferAdaptor
    private let queue = DispatchQueue(label: "dev.vbcr.vani.demo.writer", qos: .userInteractive)
    private let shared = OSAllocatedUnfairLock(initialState: Progress())

    private var timer: (any DispatchSourceTimer)?
    private var latest: CVPixelBuffer?
    /// Pictures taken but not yet used by a frame. Two at most, so that timer jitter is not counted as a drop and a
    /// burst cannot hide a gap.
    private var unused = 0
    private var began = 0.0
    /// When the pictures stopped showing anything, when the last sign of the window came, and since when, and why, the
    /// window has not been shown in its place.
    private var blankSince: Double?
    private var heard = 0.0
    private var away: (since: Double, why: String)?
    private var failure: DemoRecorderError?
    private var closed = false

    /// Paths being recorded to by this process: two recordings of one name would share a partial file.
    private static let inUse = OSAllocatedUnfairLock(initialState: Set<String>())

    var progress: Progress { shared.withLock { $0 } }

    /// `ground` is the colour a picture has where there is no window.
    init(options: DemoRecordingOptions, width: Int, height: Int, ground: CGColor, maxDuration: Double, patience: Double) throws {
        let file = try DemoOutputFile(options.url)
        guard Self.inUse.withLock({ $0.insert(file.url.path).inserted }) else {
            throw DemoRecorderError.busy("\(file.url.lastPathComponent) is already being recorded")
        }
        do {
            try file.prepare()
        } catch {
            Self.release(file)
            throw error
        }
        self.file = file
        self.width = width
        self.height = height
        self.ground = ground
        fps = options.fps
        limit = maxDuration
        self.patience = patience
        maxFrames = max(1, Int((maxDuration * Double(options.fps)).rounded()))
        do {
            writer = try AVAssetWriter(url: file.partial, fileType: .mp4)
        } catch {
            file.removePartial()
            Self.release(file)
            throw DemoRecorderError.unwritable(error.localizedDescription)
        }
        writer.shouldOptimizeForNetworkUse = true
        // About 0.12 bit a pixel: interface text stays sharp, and a still picture costs far less than this ceiling.
        var compression: [String: Any] = [
            AVVideoAverageBitRateKey: min(60_000_000, max(2_000_000, Int(Double(width * height * options.fps) * 0.12))),
            AVVideoExpectedSourceFrameRateKey: options.fps,
            AVVideoMaxKeyFrameIntervalDurationKey: 2,
        ]
        if options.codec == .h264 { compression[AVVideoProfileLevelKey] = AVVideoProfileLevelH264HighAutoLevel }
        input = AVAssetWriterInput(mediaType: .video, outputSettings: [
            AVVideoCodecKey: options.codec == .hevc ? AVVideoCodecType.hevc : AVVideoCodecType.h264,
            AVVideoWidthKey: width, AVVideoHeightKey: height,
            AVVideoColorPropertiesKey: [
                AVVideoColorPrimariesKey: AVVideoColorPrimaries_ITU_R_709_2,
                AVVideoTransferFunctionKey: AVVideoTransferFunction_ITU_R_709_2,
                AVVideoYCbCrMatrixKey: AVVideoYCbCrMatrix_ITU_R_709_2,
            ],
            AVVideoCompressionPropertiesKey: compression,
        ])
        input.expectsMediaDataInRealTime = true
        input.mediaTimeScale = CMTimeScale(options.fps * 100)
        adaptor = AVAssetWriterInputPixelBufferAdaptor(assetWriterInput: input, sourcePixelBufferAttributes: nil)
        guard writer.canAdd(input) else {
            file.removePartial()
            Self.release(file)
            throw DemoRecorderError.encoder("it does not take \(width)x\(height) \(options.codec.rawValue)")
        }
        writer.add(input)
        guard writer.startWriting() else {
            let why = writer.error?.localizedDescription ?? "it did not start"
            file.removePartial()
            Self.release(file)
            throw DemoRecorderError.unwritable(why)
        }
        writer.startSession(atSourceTime: .zero)
    }

    deinit { close(removing: true) }

    /// A new picture. The first one starts the clock.
    func offer(_ picture: CVPixelBuffer) {
        nonisolated(unsafe) let picture = picture // not written to after it is offered
        queue.async { [self] in
            guard !closed, failure == nil else { return }
            heard = CACurrentMediaTime()
            if DemoPicture.shows(picture, over: ground) {
                blankSince = nil
                if progress.blank { shared.withLock { $0.blank = false } }
            } else if blankSince == nil { blankSince = heard }
            latest = picture
            unused = min(unused + 1, 2)
            if timer == nil { begin() }
        }
    }

    /// The window was looked at and had not changed.
    func offerUnchanged() {
        queue.async { [self] in
            heard = CACurrentMediaTime()
            unused = min(unused + 1, 2)
        }
    }

    /// Whether the window is in its place now, and if not, why.
    func place(_ problem: String?) {
        queue.async { [self] in away = problem.map { (away?.since ?? CACurrentMediaTime(), $0) } }
    }

    func fail(_ error: DemoRecorderError) {
        queue.async { [self] in setFailure(error) }
    }

    /// Writes the frames still due, closes the file and gives it its name, the good one only when `good` says so.
    func finish(good: @Sendable (Progress) -> Bool) async throws -> (URL, Progress) {
        let deadline = ContinuousClock.now + .seconds(Self.maxBacklogSeconds)
        let due = queue.sync { () -> Int in
            timer?.cancel()
            return dueFrames()
        }
        while true {
            let (written, broken) = queue.sync { () -> (Bool, DemoRecorderError?) in
                append(upTo: due)
                return (progress.frames >= due, failure)
            }
            if let broken { discard(); throw broken }
            if written { break }
            if ContinuousClock.now > deadline {
                discard()
                throw DemoRecorderError.encoder("it is more than \(Int(Self.maxBacklogSeconds)) seconds behind")
            }
            // Not Task.sleep: a cancelled caller must not turn this wait into a busy loop.
            await withCheckedContinuation { c in queue.asyncAfter(deadline: .now() + 0.005) { c.resume() } }
        }
        let error: DemoRecorderError? = await withCheckedContinuation { done in
            let answered = OSAllocatedUnfairLock(initialState: false)
            let answer: @Sendable (DemoRecorderError?) -> Void = { result in
                if answered.withLock({ let was = $0; $0 = true; return was }) { return }
                done.resume(returning: result)
            }
            queue.async { [self] in
                guard !closed else { return answer(failure ?? .captureStopped("the recording was cancelled")) }
                input.markAsFinished()
                writer.endSession(atSourceTime: CMTime(value: CMTimeValue(progress.frames), timescale: CMTimeScale(fps)))
                writer.finishWriting { [self] in
                    answer(writer.status == .completed ? nil : .encoder(writer.error?.localizedDescription ?? "the file was not completed"))
                }
            }
            queue.asyncAfter(deadline: .now() + 30) { answer(.encoder("closing the file took more than 30 seconds")) }
        }
        if let error { discard(); throw error }
        let all = progress, passed = good(all), url: URL
        do { url = try queue.sync { try file.commit(good: passed) } } catch { discard(); throw error }
        queue.sync { close(removing: false) }
        return (url, all)
    }

    /// Ends an unfinished recording and removes its file. Safe to call at any time, more than once.
    func discard() { queue.sync { close(removing: true) } }

    // MARK: - On the queue

    private func begin() {
        began = CACurrentMediaTime()
        append(upTo: 1)
        let t = DispatchSource.makeTimerSource(flags: .strict, queue: queue)
        t.schedule(deadline: .now() + 1 / Double(fps), repeating: 1 / Double(fps), leeway: .milliseconds(1))
        t.setEventHandler { [weak self] in self?.tick() }
        timer = t
        t.resume()
    }

    private func dueFrames() -> Int {
        latest == nil ? 0 : Int((CACurrentMediaTime() - began) * Double(fps)) + 1
    }

    private func tick() {
        guard !closed, failure == nil else { return }
        let due = dueFrames()
        guard due <= maxFrames else { return setFailure(.timeLimit(seconds: limit)) }
        append(upTo: due)
        if let lost = lost() { return setFailure(.poorTake(lost)) }
        if Double(due - progress.frames) > Self.maxBacklogSeconds * Double(fps) {
            setFailure(.encoder("it is more than \(Int(Self.maxBacklogSeconds)) seconds behind"))
        }
    }

    /// A film of nothing must not go on, let alone pass: the file would have the right length and no dropped frames.
    private func lost() -> String? {
        let now = CACurrentMediaTime()
        func at(_ t: Double) -> String { String(format: "from %.1f s on", max(0, t - began)) }
        if let away, now - away.since > patience { return "\(at(away.since)) \(away.why)" }
        if let blankSince, now - blankSince > patience { return "\(at(blankSince)) the picture is blank" }
        if now - heard > patience { return "\(at(heard)) no new picture of the window came" }
        return nil
    }

    private func append(upTo due: Int) {
        guard !closed, failure == nil, let latest else { return }
        while progress.frames < due, input.isReadyForMoreMediaData {
            let time = CMTime(value: CMTimeValue(progress.frames), timescale: CMTimeScale(fps))
            guard adaptor.append(latest, withPresentationTime: time) else {
                return setFailure(.encoder(writer.error?.localizedDescription ?? "it refused a frame"))
            }
            let missed = unused == 0
            if !missed { unused -= 1 }
            shared.withLock {
                $0.frames += 1
                if missed { $0.dropped += 1 }
            }
        }
    }

    private func setFailure(_ error: DemoRecorderError) {
        guard !closed, failure == nil else { return }
        failure = error
        close(removing: true)
        onFailure?(error)
    }

    private func close(removing: Bool) {
        guard !closed else { return }
        closed = true
        timer?.cancel()
        timer = nil
        latest = nil
        if removing {
            if writer.status == .writing { writer.cancelWriting() }
            file.removePartial()
        }
        Self.release(file)
    }

    private static func release(_ file: DemoOutputFile) {
        _ = inUse.withLock { $0.remove(file.url.path) }
    }
}
#endif
