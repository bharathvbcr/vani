#if !MAC_APP_STORE
import AppKit
import CoreVideo
import Metal
import os
import QuartzCore

// The in-process backend: this app's windows, drawn by the app itself. It is the fallback for when ScreenCaptureKit
// (DemoRecorderScreenCapture.swift) is too old or gives nothing.
//
// How, and why this way (measured 2026-12-23, macOS 27.3, a 1200x800 pt SwiftUI split view at 2x, thread CPU time):
//   NSView.cacheDisplay   150-230 ms a frame on the main thread, and a macOS 26 glass sidebar comes out black
//   CALayer.render(in:)   the same drawing path and the same holes
//   CARenderer on the live layer tree   blank: those layers belong to the window's own context
//   a copy of the layer tree, drawn by CARenderer   2-4 ms on the main thread, 4-9 ms on another
// So the main thread only copies what each layer holds (geometry, colours, a reference to its contents) into
// DemoLayerNode values. Another thread builds fresh layers from them and Core Animation composites those on the GPU,
// straight into the pixel buffer the encoder takes.
//
// Symbols keep their tint but not the vibrancy that lightens them in a sidebar: dark there, on a dark one hard to see.
// What it cannot draw: Liquid Glass (what lies on it is drawn), a popover's arrow, the main window's round corners,
// menus, Metal, video, tiled and other layers that draw outside `contents`, the real pointer, and the window server's
// own effects (shadows of sheets and popovers are redrawn here; a sheet's slide-in is not).

/// One layer's visible state, copied on the main actor. Immutable after `init`, which is what makes sending it safe.
final class DemoLayerNode: @unchecked Sendable {
    private enum Kind {
        case plain
        case gradient(colors: [Any]?, locations: [NSNumber]?, start: CGPoint, end: CGPoint, type: CAGradientLayerType)
        case shape(path: CGPath?, fill: CGColor?, stroke: CGColor?, width: CGFloat, rule: CAShapeLayerFillRule,
                   start: CGFloat, end: CGFloat, cap: CAShapeLayerLineCap, join: CAShapeLayerLineJoin, dash: [NSNumber]?)
    }

    /// Deeper trees than this are cut: SwiftUI's own are under 60.
    private static let maxDepth = 400

    private let kind: Kind
    private let bounds: CGRect, position: CGPoint, anchor: CGPoint, z: CGFloat, anchorZ: CGFloat
    private let transform: CATransform3D, sublayerTransform: CATransform3D
    private let opacity: Float, clips: Bool, flipped: Bool, doubleSided: Bool
    private let background: CGColor?, radius: CGFloat, corners: CACornerMask, curve: CALayerCornerCurve
    private let borderWidth: CGFloat, borderColor: CGColor?
    private let shadowOpacity: Float, shadowRadius: CGFloat, shadowOffset: CGSize, shadowColor: CGColor?, shadowPath: CGPath?
    private let contents: Any?
    private let contentsRect: CGRect, contentsCenter: CGRect, contentsScale: CGFloat, gravity: CALayerContentsGravity
    private let magnification: CALayerContentsFilter, minification: CALayerContentsFilter
    private let filters: [Any]?, compositing: Any?
    private let mask: DemoLayerNode?, children: [DemoLayerNode]

    /// Nil for a layer that shows nothing.
    @MainActor
    init?(_ model: CALayer, drawings: DemoLayerDrawings, depth: Int = 0) {
        guard !model.isHidden, depth < Self.maxDepth else { return nil }
        // Only an animating layer differs from its model, and asking every layer for its presentation doubles the cost.
        let l = model.animationKeys()?.isEmpty == false ? model.presentation() ?? model : model
        guard l.opacity > 0 else { return nil }
        if let g = l as? CAGradientLayer {
            kind = .gradient(colors: g.colors, locations: g.locations, start: g.startPoint, end: g.endPoint, type: g.type)
        } else if let s = l as? CAShapeLayer {
            kind = .shape(path: s.path, fill: s.fillColor, stroke: s.strokeColor, width: s.lineWidth, rule: s.fillRule,
                          start: s.strokeStart, end: s.strokeEnd, cap: s.lineCap, join: s.lineJoin, dash: s.lineDashPattern)
        } else {
            kind = .plain
        }
        bounds = l.bounds; position = l.position; anchor = l.anchorPoint; z = l.zPosition; anchorZ = l.anchorPointZ
        transform = l.transform; sublayerTransform = l.sublayerTransform
        opacity = l.opacity; clips = l.masksToBounds; flipped = model.isGeometryFlipped; doubleSided = l.isDoubleSided
        background = l.backgroundColor; radius = l.cornerRadius; corners = l.maskedCorners; curve = l.cornerCurve
        borderWidth = l.borderWidth; borderColor = l.borderColor
        shadowOpacity = l.shadowOpacity; shadowRadius = l.shadowRadius; shadowOffset = l.shadowOffset
        shadowColor = l.shadowColor; shadowPath = l.shadowPath
        contentsScale = l.contentsScale; gravity = l.contentsGravity
        contentsRect = l.contentsRect; contentsCenter = l.contentsCenter
        magnification = l.magnificationFilter; minification = l.minificationFilter
        contents = model.contents.flatMap { drawings.portable($0, of: model) }
        filters = model.filters
        // What a symbol blends with is not here, and the blend alone draws nothing.
        compositing = DemoLayerDrawings.isSymbol(model) ? nil : model.compositingFilter
        mask = model.mask.flatMap { DemoLayerNode($0, drawings: drawings, depth: depth + 1) }
        children = (model.sublayers ?? []).compactMap { DemoLayerNode($0, drawings: drawings, depth: depth + 1) }
    }

    /// A layer that is one picture, for a window whose views are not layer-backed.
    init(picture: CGImage, size: CGSize) {
        kind = .plain
        bounds = CGRect(origin: .zero, size: size); position = .zero; anchor = .zero; z = 0; anchorZ = 0
        transform = CATransform3DIdentity; sublayerTransform = CATransform3DIdentity
        opacity = 1; clips = false; flipped = false; doubleSided = true
        background = nil; radius = 0; corners = []; curve = .circular; borderWidth = 0; borderColor = nil
        shadowOpacity = 0; shadowRadius = 0; shadowOffset = .zero; shadowColor = nil; shadowPath = nil
        contents = picture
        contentsRect = CGRect(x: 0, y: 0, width: 1, height: 1); contentsCenter = contentsRect; contentsScale = 1; gravity = .resize
        magnification = .linear; minification = .linear; filters = nil; compositing = nil; mask = nil; children = []
    }

    /// A new layer tree showing this state. Called on the renderer's queue, inside its transaction.
    func build() -> CALayer {
        let l: CALayer
        switch kind {
        case .plain:
            l = CALayer()
        case let .gradient(colors, locations, start, end, type):
            let g = CAGradientLayer()
            g.colors = colors; g.locations = locations; g.startPoint = start; g.endPoint = end; g.type = type
            l = g
        case let .shape(path, fill, stroke, width, rule, start, end, cap, join, dash):
            let s = CAShapeLayer()
            s.path = path; s.fillColor = fill; s.strokeColor = stroke; s.lineWidth = width; s.fillRule = rule
            s.strokeStart = start; s.strokeEnd = end; s.lineCap = cap; s.lineJoin = join; s.lineDashPattern = dash
            l = s
        }
        l.bounds = bounds; l.position = position; l.anchorPoint = anchor; l.zPosition = z; l.anchorPointZ = anchorZ
        l.transform = transform; l.sublayerTransform = sublayerTransform
        l.opacity = opacity; l.masksToBounds = clips; l.isGeometryFlipped = flipped; l.isDoubleSided = doubleSided
        l.backgroundColor = background; l.cornerRadius = radius; l.maskedCorners = corners; l.cornerCurve = curve
        l.borderWidth = borderWidth; l.borderColor = borderColor
        l.shadowOpacity = shadowOpacity; l.shadowRadius = shadowRadius; l.shadowOffset = shadowOffset
        l.shadowColor = shadowColor; l.shadowPath = shadowPath
        if let contents {
            l.contents = contents
            l.contentsRect = contentsRect; l.contentsCenter = contentsCenter; l.contentsScale = contentsScale
            l.contentsGravity = gravity; l.magnificationFilter = magnification; l.minificationFilter = minification
        }
        if let filters { l.filters = filters }
        if let compositing { l.compositingFilter = compositing }
        if let mask { l.mask = mask.build() }
        if !children.isEmpty { l.sublayers = children.map { $0.build() } }
        return l
    }
}

/// Images of what layers draw themselves (text, symbols, AppKit controls). Core Animation keeps such a drawing in a
/// backing store that only the layer's own context can show, so the layer is asked to draw again, on the main thread:
/// about 0.1 ms each, and a busy window has a hundred. The images are kept, and there is no public way to hear that a
/// layer has redrawn, so they are refreshed in turn within `budget`: a new or resized layer at once, changed text in an
/// old one a few frames later at worst.
@MainActor
final class DemoLayerDrawings {
    private struct Entry {
        weak var layer: CALayer?
        let store: ObjectIdentifier, bounds: CGRect, scale: CGFloat
        let image: CGImage
        let cost: Double
        let slot: Int
    }

    /// Frames after which a drawing is refreshed whatever it costs: a second at most, at 30 frames a second.
    static let longestTurn = 30

    private let budget: Double
    private var entries: [ObjectIdentifier: Entry] = [:]
    private var frame = 0, period = 1, slots = 0

    /// Seconds a frame may spend on refreshing what is already known.
    init(budget: Double = 0.003) { self.budget = budget }

    func beginFrame() {
        frame += 1
        if frame % 30 == 0 { entries = entries.filter { $0.value.layer != nil } }
        period = max(1, Int(min(entries.values.reduce(0) { $0 + $1.cost } / budget, Double(Self.longestTurn)).rounded(.up)))
    }

    /// Whether a layer may be an SF Symbol or another template image: a small black picture that Core Animation gives its
    /// colour in a way only the layer itself knows. Small pictures that are not one come to no harm.
    static func isSymbol(_ l: CALayer) -> Bool {
        guard let contents = l.contents, CFGetTypeID(contents as CFTypeRef) == CGImage.typeID else { return false }
        return max(l.bounds.width, l.bounds.height) <= 128 && l.sublayers?.isEmpty != false && l.mask == nil
            && l.opacity == 1 && l.animationKeys()?.isEmpty != false // the spokes of a spinner are neither
            && l.backgroundColor == nil && l.borderWidth == 0 && l.shadowOpacity == 0 && l.cornerRadius == 0
    }

    /// `contents` as something another layer can show.
    func portable(_ contents: Any, of l: CALayer) -> Any? {
        // Images and surfaces are shared as they are; CATintedImage and the like have no public type but are images too.
        guard "\(CFCopyTypeIDDescription(CFGetTypeID(contents as CFTypeRef)) ?? "" as CFString)" == "CABackingStore" || Self.isSymbol(l)
        else { return contents }
        let key = ObjectIdentifier(l), store = ObjectIdentifier(contents as AnyObject)
        let old = entries[key].flatMap { $0.layer === l && $0.store == store && $0.bounds == l.bounds && $0.scale == l.contentsScale ? $0 : nil }
        if let old, (frame + old.slot) % period != 0 { return old.image }
        let begin = CACurrentMediaTime()
        guard let image = draw(l) else { return old?.image }
        slots += 1
        entries[key] = Entry(layer: l, store: store, bounds: l.bounds, scale: l.contentsScale, image: image,
                             cost: CACurrentMediaTime() - begin, slot: old?.slot ?? slots)
        return image
    }

    private func draw(_ l: CALayer) -> CGImage? {
        let s = max(l.contentsScale, 1), w = Int((l.bounds.width * s).rounded(.up)), h = Int((l.bounds.height * s).rounded(.up))
        guard w > 0, h > 0, w <= 16384, h <= 16384, let space = CGColorSpace(name: CGColorSpace.sRGB),
              let c = CGContext(data: nil, width: w, height: h, bitsPerComponent: 8, bytesPerRow: 0, space: space,
                                bitmapInfo: CGImageAlphaInfo.premultipliedFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue)
        else { return nil }
        c.scaleBy(x: s, y: s)
        if l.contentsAreFlipped() {
            c.translateBy(x: 0, y: l.bounds.height)
            c.scaleBy(x: 1, y: -1)
        }
        c.translateBy(x: -l.bounds.minX, y: -l.bounds.minY)
        if Self.isSymbol(l) { l.render(in: c) } else { l.draw(in: c) }
        return c.makeImage()
    }
}

/// The windows of one frame, back to front, in screen points.
struct DemoScene: @unchecked Sendable { // CGColor and DemoLayerNode are immutable
    enum Role: Sendable { case main, sheet, popover, panel }
    struct Window {
        let node: DemoLayerNode
        let frame: CGRect
        /// The part that shows: a popover's window is larger than its body, for the arrow and the glow.
        let body: CGRect
        let opacity: CGFloat
        let role: Role
        let fill: CGColor?
    }

    let main: CGRect
    let windows: [Window]

    /// What the picture must hold: the main window and whatever sticks out of it, up to half its size on each side, so
    /// one stray window on another display cannot shrink the app to a dot.
    var content: CGRect { Self.content(main: main, bodies: windows.map(\.body)) }

    static func content(main: CGRect, bodies: [CGRect]) -> CGRect {
        let reach = main.insetBy(dx: -main.width / 2, dy: -main.height / 2)
        return bodies.reduce(main) { r, body in
            let seen = body.intersection(reach)
            return seen.isNull || seen.isEmpty ? r : r.union(seen)
        }
    }

    /// The same rectangle for a backend that does not need the layers.
    @MainActor
    static func content(of window: NSWindow) -> CGRect {
        content(main: window.frame, bodies: members(of: window).map(\.frame))
    }

    /// Everything of this app that belongs to `window`: its sheets, its child windows (popovers are child windows of
    /// the window they point into) and theirs, and floating panels over it. In no order.
    @MainActor
    static func members(of window: NSWindow) -> [NSWindow] {
        var seen: Set<ObjectIdentifier> = [], found: [NSWindow] = []
        func add(_ w: NSWindow) {
            guard seen.insert(ObjectIdentifier(w)).inserted else { return }
            if w === window || w.isVisible { found.append(w) }
            w.sheets.forEach(add)
            w.childWindows?.forEach(add)
        }
        add(window)
        for w in NSApplication.shared.windows
        where w is NSPanel && w.isVisible && !w.isSheet && w.parent == nil && w.level > .normal && w.frame.intersects(window.frame) {
            add(w)
        }
        return found
    }

    /// The same windows, back to front as the window server has them.
    @MainActor
    static func family(of window: NSWindow) -> [NSWindow] {
        let found = members(of: window)
        let order = NSWindow.windowNumbers(options: [.allSpaces]) ?? []
        let rank = Dictionary(zip(order.map(\.intValue), order.indices), uniquingKeysWith: { a, _ in a })
        // A window the server does not list yet has just been opened, so it goes in front, in the order found.
        return found.enumerated().sorted {
            let a = $0.element === window ? Int.max : rank[$0.element.windowNumber] ?? -1
            let b = $1.element === window ? Int.max : rank[$1.element.windowNumber] ?? -1
            return a == b ? $0.offset < $1.offset : a > b
        }.map(\.element)
    }

    @MainActor
    init?(of window: NSWindow, drawings: DemoLayerDrawings, opacity: (NSWindow) -> CGFloat) {
        drawings.beginFrame()
        main = window.frame
        windows = Self.family(of: window).compactMap { w in
            let alpha = min(max(opacity(w), 0), 1)
            guard alpha > 0, w.frame.width >= 1, w.frame.height >= 1, let node = Self.node(of: w, drawings) else { return nil }
            let role: Role = w === window ? .main : w.isSheet ? .sheet : w.className.contains("Popover") ? .popover : .panel
            var body = w.frame
            if role == .popover, let content = w.contentView {
                body = w.convertToScreen(content.convert(content.safeAreaRect, to: nil)).intersection(w.frame)
                if body.isNull || body.isEmpty { body = w.frame }
            }
            var fill: CGColor?
            w.effectiveAppearance.performAsCurrentDrawingAppearance {
                // A clear or glass window draws nothing behind its content here; a panel that is meant to be clear stays so.
                fill = role == .panel ? nil : NSColor.windowBackgroundColor.usingColorSpace(.sRGB)?.cgColor
            }
            return Window(node: node, frame: w.frame, body: body, opacity: alpha, role: role, fill: fill)
        }
        guard windows.contains(where: { $0.role == .main }) else { return nil }
    }

    /// The window's whole frame (title bar and toolbar with it), not just its content view.
    @MainActor
    private static func node(of w: NSWindow, _ drawings: DemoLayerDrawings) -> DemoLayerNode? {
        guard let content = w.contentView else { return nil }
        let frameView = content.superview ?? content
        if let layer = frameView.layer { return DemoLayerNode(layer, drawings: drawings) }
        guard let rep = frameView.bitmapImageRepForCachingDisplay(in: frameView.bounds) else { return nil }
        frameView.cacheDisplay(in: frameView.bounds, to: rep)
        return rep.cgImage.map { DemoLayerNode(picture: $0, size: frameView.bounds.size) }
    }
}

/// The fixed picture a recording is made in: the starting size of the window, whatever the window does afterwards.
struct DemoCanvas: @unchecked Sendable, Equatable { // CGColor is immutable
    let width: Int, height: Int
    /// Pixels per point.
    let scale: CGFloat
    let background: CGColor

    /// `limit` is the encoder's largest frame; a bigger window is recorded at a smaller scale. Sides are even because
    /// 4:2:0 video needs it, rounded up so that a window of odd size is not resampled to lose a pixel.
    init?(size: CGSize, scale: CGFloat, background: CGColor, limit: CGSize) {
        guard size.width.isFinite, size.height.isFinite, size.width >= 1, size.height >= 1, scale > 0, scale.isFinite else { return nil }
        let long = max(size.width, size.height), short = min(size.width, size.height)
        let s = min(scale, limit.width / long, limit.height / short)
        func even(_ v: CGFloat) -> Int { max(2, Int((v * s - 0.001).rounded(.up) / 2 + 0.5) * 2) }
        width = even(size.width); height = even(size.height); self.scale = s; self.background = background
    }

    /// Where screen rectangle `content` goes: scaled down to fit, never up, and centred on whole pixels.
    func place(_ content: CGRect) -> (scale: CGFloat, x: CGFloat, y: CGFloat) {
        guard content.width > 0, content.height > 0 else { return (scale, 0, 0) }
        let s = min(scale, CGFloat(width) / content.width, CGFloat(height) / content.height)
        return (s, ((CGFloat(width) - content.width * s) / 2).rounded(.down), ((CGFloat(height) - content.height * s) / 2).rounded(.down))
    }

    @MainActor
    static func neutral(for window: NSWindow) -> CGColor {
        let dark = window.effectiveAppearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
        return CGColor(srgbRed: dark ? 0.16 : 0.88, green: dark ? 0.16 : 0.88, blue: dark ? 0.17 : 0.89, alpha: 1)
    }
}

/// The one thread Core Animation draws on here. It is never ended: Core Animation keeps a transaction and its layers per
/// thread, and when a thread that drew ends (a dispatch queue's come and go) it logs a warning for each of them.
final class DemoRenderThread: Sendable {
    static let shared = DemoRenderThread()

    private let jobs = OSAllocatedUnfairLock(initialState: [@Sendable () -> Void]())
    private let signal = DispatchSemaphore(value: 0)

    private init() {
        let thread = Thread { [jobs, signal] in
            while true {
                signal.wait()
                let job = jobs.withLock { $0.removeFirst() }
                autoreleasepool { job() }
            }
        }
        thread.name = "dev.vbcr.vani.demo.render"
        // A busy Mac otherwise leaves a frame waiting for longer than it takes to draw.
        thread.qualityOfService = .userInteractive
        thread.start()
    }

    func async(_ job: @escaping @Sendable () -> Void) {
        jobs.withLock { $0.append(job) }
        signal.signal()
    }
}

/// Draws scenes into pixel buffers. Used on DemoRenderThread only, except `init`.
final class DemoSceneRenderer: @unchecked Sendable {
    let canvas: DemoCanvas
    private let queue: any MTLCommandQueue
    private let pool: CVPixelBufferPool
    private let textures: CVMetalTextureCache
    private let root = CALayer()
    private var renderer: CARenderer?

    init(canvas: DemoCanvas) throws {
        self.canvas = canvas
        guard let device = MTLCreateSystemDefaultDevice(), let queue = device.makeCommandQueue() else {
            throw DemoRecorderError.unavailable("this Mac has no Metal device to draw with")
        }
        self.queue = queue
        var cache: CVMetalTextureCache?
        CVMetalTextureCacheCreate(nil, nil, device, nil, &cache)
        var pool: CVPixelBufferPool?
        CVPixelBufferPoolCreate(nil, nil, [
            kCVPixelBufferPixelFormatTypeKey: kCVPixelFormatType_32BGRA,
            kCVPixelBufferWidthKey: canvas.width, kCVPixelBufferHeightKey: canvas.height,
            kCVPixelBufferMetalCompatibilityKey: true, kCVPixelBufferIOSurfacePropertiesKey: [String: Any](),
        ] as CFDictionary, &pool)
        guard let cache, let pool else { throw DemoRecorderError.unavailable("no \(canvas.width)x\(canvas.height) frame buffers") }
        textures = cache
        self.pool = pool
    }

    /// Draws, and calls `done` from Metal's own thread once the GPU has finished, in the order of the calls. The next
    /// scene can be handed over before that.
    func draw(_ scene: DemoScene, done: @escaping @Sendable (Result<CVPixelBuffer, DemoRecorderError>) -> Void) {
        do { try submit(scene, done) } catch {
            done(.failure(error as? DemoRecorderError ?? .unavailable(error.localizedDescription)))
        }
    }

    private func submit(_ scene: DemoScene, _ done: @escaping @Sendable (Result<CVPixelBuffer, DemoRecorderError>) -> Void) throws {
        var made: CVPixelBuffer?, wrapped: CVMetalTexture?
        CVPixelBufferPoolCreatePixelBuffer(nil, pool, &made)
        guard let buffer = made else { throw DemoRecorderError.unavailable("out of frame buffers") }
        CVMetalTextureCacheCreateTextureFromImage(nil, textures, buffer, [
            kCVMetalTextureUsage: MTLTextureUsage([.renderTarget, .shaderRead, .shaderWrite]).rawValue,
        ] as CFDictionary, .bgra8Unorm, canvas.width, canvas.height, 0, &wrapped)
        guard let wrapped, let texture = CVMetalTextureGetTexture(wrapped) else {
            throw DemoRecorderError.unavailable("the frame buffer is not a Metal texture")
        }
        CATransaction.begin()
        CATransaction.setDisableActions(true)
        let r: CARenderer
        if let renderer {
            r = renderer
            r.setDestination(texture)
        } else {
            r = CARenderer(mtlTexture: texture, options: [
                kCARendererColorSpace: CGColorSpace(name: CGColorSpace.sRGB) as Any,
                kCARendererMetalCommandQueue: queue,
            ])
            root.anchorPoint = .zero
            root.bounds = CGRect(x: 0, y: 0, width: canvas.width, height: canvas.height)
            root.backgroundColor = canvas.background
            r.layer = root
            r.bounds = root.bounds
            renderer = r
        }
        root.sublayers = [stage(scene)]
        CATransaction.commit()
        CATransaction.flush()
        r.beginFrame(atTime: CACurrentMediaTime(), timeStamp: nil)
        r.addUpdate(r.bounds)
        r.render()
        r.endFrame()
        // Core Animation's work is on our queue, so an empty buffer behind it ends when the picture is done.
        guard let end = queue.makeCommandBuffer() else { throw DemoRecorderError.unavailable("the GPU queue is gone") }
        nonisolated(unsafe) let picture = buffer, target = wrapped // the target must outlive the drawing
        end.addCompletedHandler { end in
            withExtendedLifetime(target) {
                if let error = end.error { return done(.failure(.unavailable("the GPU failed: \(error.localizedDescription)"))) }
                Self.tag(picture)
                done(.success(picture))
            }
        }
        end.commit()
    }

    /// Says the pixels are already what the movie's colour tags say, so the encoder does not convert them.
    static func tag(_ buffer: CVPixelBuffer) {
        for (key, value) in [(kCVImageBufferColorPrimariesKey, kCVImageBufferColorPrimaries_ITU_R_709_2),
                             (kCVImageBufferTransferFunctionKey, kCVImageBufferTransferFunction_ITU_R_709_2),
                             (kCVImageBufferYCbCrMatrixKey, kCVImageBufferYCbCrMatrix_ITU_R_709_2)] {
            CVBufferSetAttachment(buffer, key, value, .shouldPropagate)
        }
    }

    /// Lets go of the layers on the thread that made them; released after it has ended, each one logs a warning.
    func clear() {
        CATransaction.begin()
        root.sublayers = nil
        renderer?.layer = nil
        renderer = nil
        CATransaction.commit()
        CATransaction.flush()
    }

    /// The scene in canvas pixels. A Metal texture's first row is the top one and layers count from the bottom, hence
    /// the mirror.
    private func stage(_ scene: DemoScene) -> CALayer {
        let content = scene.content, at = canvas.place(content)
        let stage = CALayer()
        stage.anchorPoint = .zero
        stage.position = CGPoint(x: at.x, y: at.y + content.height * at.scale)
        stage.transform = CATransform3DMakeScale(at.scale, -at.scale, 1)
        for w in scene.windows {
            let holder = CALayer()
            holder.anchorPoint = .zero
            holder.bounds = CGRect(origin: .zero, size: w.frame.size)
            holder.position = CGPoint(x: w.frame.minX - content.minX, y: w.frame.minY - content.minY)
            holder.opacity = Float(w.opacity)
            let body = w.body.offsetBy(dx: -w.frame.minX, dy: -w.frame.minY)
            let radius: CGFloat = w.role == .sheet || w.role == .popover ? 12 : 0
            if let fill = w.fill {
                let back = CALayer()
                back.frame = body
                back.backgroundColor = fill
                back.cornerRadius = radius
                if w.role != .main {
                    back.borderWidth = 0.5
                    back.borderColor = CGColor(gray: 0.5, alpha: 0.5)
                    back.shadowOpacity = 0.35
                    back.shadowRadius = 14
                    back.shadowOffset = CGSize(width: 0, height: -5)
                    back.shadowPath = CGPath(roundedRect: back.bounds, cornerWidth: radius, cornerHeight: radius, transform: nil)
                }
                holder.addSublayer(back)
            }
            let clip = CALayer()
            clip.frame = w.role == .popover ? body : holder.bounds
            clip.bounds.origin = clip.frame.origin
            clip.masksToBounds = true
            clip.cornerRadius = radius
            let layer = w.node.build()
            layer.anchorPoint = .zero
            layer.position = .zero
            clip.addSublayer(layer)
            holder.addSublayer(clip)
            stage.addSublayer(holder)
        }
        return stage
    }
}
#endif
