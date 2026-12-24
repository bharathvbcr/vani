#if !MAC_APP_STORE
import AppKit
import SwiftUI

/// Caption, spotlight and pointer, drawn over the demo window.
///
/// They live in a borderless child panel of the main window rather than in its view tree, because a sheet is a
/// window of its own and would cover anything drawn below it. The panel takes no clicks and never becomes key,
/// is hidden from accessibility, and hangs off whatever is frontmost over the main window: the window server keeps
/// a sheet, a popover or the Studio above its parent's other children however they are ordered, so only a child
/// of that window is drawn over it. A recording must therefore take the main window's descendants, not only its
/// direct children.
@MainActor
final class DemoOverlay {
    let model = DemoOverlayModel()
    private var panel: DemoOverlayPanel?
    private weak var host: NSWindow?
    private var observers: [NSObjectProtocol] = []
    private var expiry: [String: Task<Void, Never>] = [:]

    var window: NSWindow? { panel }

    func attach(to window: NSWindow) {
        if host === window, let panel { panel.setFrame(window.frame, display: true); raise(); return }
        detach()
        let p = DemoOverlayPanel(contentRect: window.frame, styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
        p.isOpaque = false
        p.backgroundColor = .clear
        p.hasShadow = false
        p.ignoresMouseEvents = true
        p.hidesOnDeactivate = false
        p.isReleasedWhenClosed = false
        p.animationBehavior = .none
        p.setAccessibilityHidden(true)
        p.contentView = NSHostingView(rootView: DemoOverlayView(model: model))
        window.addChildWindow(p, ordered: .above)
        p.setFrame(window.frame, display: true)
        panel = p
        host = window
        let center = NotificationCenter.default
        for name in [NSWindow.didResizeNotification, NSWindow.didEndSheetNotification, NSWindow.didBecomeKeyNotification,
                     NSWindow.didChangeOcclusionStateNotification, NSPopover.didShowNotification, NSPopover.didCloseNotification] {
            observers.append(center.addObserver(forName: name, object: nil, queue: .main) { [weak self] note in
                let mine = (note.object as? NSWindow).map { ObjectIdentifier($0) }
                MainActor.assumeIsolated {
                    guard let self, let host = self.host, mine != self.panel.map({ ObjectIdentifier($0) }) else { return }
                    if self.panel?.frame != host.frame { self.panel?.setFrame(host.frame, display: true) }
                    self.raise()
                }
            })
        }
        raise()
    }

    /// Moves the panel onto the frontmost window over the main one.
    func raise() { if let host { hang(from: Self.top(of: host, except: panel)) } }

    /// Back onto the main window, before what the panel hangs from closes and takes it along.
    func settleOnHost() { if let host { hang(from: host) } }

    private func hang(from window: NSWindow) {
        guard let panel, let host, panel.parent !== window else { return }
        panel.parent?.removeChildWindow(panel)
        window.addChildWindow(panel, ordered: .above)
        panel.setFrame(host.frame, display: true)
    }

    /// The end of the chain of sheets, popovers and child windows over `window`; a sheet covers its siblings.
    static func top(of window: NSWindow, except panel: NSWindow?) -> NSWindow {
        var at = window, seen = [window]
        while let next = at.attachedSheet ?? at.childWindows?.last(where: { $0 !== panel && $0.isVisible }), !seen.contains(next) {
            seen.append(next)
            at = next
        }
        return at
    }

    func detach() {
        observers.forEach(NotificationCenter.default.removeObserver)
        observers = []
        if let panel { panel.parent?.removeChildWindow(panel); panel.orderOut(nil) }
        panel = nil
        host = nil
    }

    /// A screen rectangle in the overlay's own coordinates, whose origin is the top left.
    func local(_ r: NSRect) -> CGRect? {
        guard let f = panel?.frame else { return nil }
        return CGRect(x: r.minX - f.minX, y: f.maxY - r.maxY, width: r.width, height: r.height)
    }

    /// Clears one part after `ms`, unless it is set again first.
    func expire(_ part: String, after ms: Double?, _ clear: @escaping @MainActor () -> Void) {
        expiry[part]?.cancel()
        expiry[part] = nil
        guard let ms else { return }
        expiry[part] = Task {
            try? await Task.sleep(for: .milliseconds(ms))
            if !Task.isCancelled { clear() }
        }
    }

    func clear() {
        expiry.values.forEach { $0.cancel() }
        expiry = [:]
        model.caption = nil
        model.spotlight = nil
        model.pointer = nil
    }
}

private final class DemoOverlayPanel: NSPanel {
    override var canBecomeKey: Bool { false }
    override var canBecomeMain: Bool { false }
    // A child panel is otherwise pushed below the menu bar when the main window touches it.
    override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect { frameRect }
}

@MainActor
@Observable
final class DemoOverlayModel {
    struct Caption: Equatable { var text: String; var title: Bool }
    var caption: Caption?
    var spotlight: CGRect?
    var pointer: CGPoint?
    /// Counts clicks, so two at the same place both ripple.
    var clicks = 0
    static let move = 0.6
}

struct DemoOverlayView: View {
    let model: DemoOverlayModel
    @Environment(\.accessibilityReduceMotion) private var still

    var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .topLeading) {
                if let hole = model.spotlight {
                    Spotlight(hole: hole.insetBy(dx: -8, dy: -8))
                        .fill(Color.black.opacity(0.5), style: FillStyle(eoFill: true))
                        .overlay {
                            RoundedRectangle(cornerRadius: 10)
                                .strokeBorder(Color.semanticAccent, lineWidth: 2)
                                .frame(width: hole.width + 16, height: hole.height + 16)
                                .position(x: hole.midX, y: hole.midY)
                        }
                        .transition(.opacity)
                }
                if let c = model.caption { caption(c, in: geo.size).transition(.opacity) }
                if let p = model.pointer {
                    ZStack {
                        if model.clicks > 0 { Ripple(still: still).id(model.clicks) }
                        // The arrow's tip is its top left corner, which is the point it shows.
                        Image(systemName: "cursorarrow").font(.system(size: 26, weight: .semibold))
                            .foregroundStyle(.white)
                            .shadow(color: .black.opacity(0.9), radius: 1.5)
                            .offset(x: 8, y: 12)
                    }
                    .position(p)
                }
            }
            .frame(width: geo.size.width, height: geo.size.height)
        }
        .motionSafeAnimation(.easeInOut(duration: DemoOverlayModel.move), value: model.pointer)
        .motionSafeAnimation(.easeInOut(duration: 0.3), value: model.spotlight)
        .motionSafeAnimation(.easeInOut(duration: 0.25), value: model.caption)
        .allowsHitTesting(false)
        .accessibilityHidden(true)
        .ignoresSafeArea()
    }

    /// Whether a caption goes to the top: when it would cover the end of what the spotlight shows, and there is room.
    static func captionAtTop(spotlight: CGRect?, height: CGFloat) -> Bool {
        guard let hole = spotlight?.insetBy(dx: -8, dy: -8) else { return false }
        return hole.maxY > height - bottomInset - captionHeight && hole.minY > topInset + captionHeight
    }
    private static let bottomInset: CGFloat = 36, topInset: CGFloat = 60, captionHeight: CGFloat = 60

    @ViewBuilder private func caption(_ c: DemoOverlayModel.Caption, in size: CGSize) -> some View {
        if c.title {
            Text(verbatim: c.text)
                .font(.system(size: 40, weight: .bold))
                .foregroundStyle(.white)
                .multilineTextAlignment(.center)
                .padding(48)
                .frame(width: size.width, height: size.height)
                .background(Color.black.opacity(0.78))
        } else {
            let atTop = Self.captionAtTop(spotlight: model.spotlight, height: size.height)
            Text(verbatim: c.text)
                .font(.title2.weight(.semibold))
                .foregroundStyle(.white)
                .multilineTextAlignment(.center)
                .padding(.horizontal, 22)
                .padding(.vertical, 12)
                .background(Color.black.opacity(0.82), in: RoundedRectangle(cornerRadius: 12))
                .overlay(alignment: .leading) {
                    RoundedRectangle(cornerRadius: 2).fill(Color.semanticAccent).frame(width: 4).padding(.vertical, 10).padding(.leading, 8)
                }
                .frame(maxWidth: min(size.width * 0.8, 900))
                .frame(width: size.width, height: size.height, alignment: atTop ? .top : .bottom)
                .offset(y: atTop ? Self.topInset : -Self.bottomInset)
        }
    }

    private struct Spotlight: Shape {
        var hole: CGRect
        var animatableData: AnimatablePair<CGRect.AnimatableData, EmptyAnimatableData> {
            get { .init(hole.animatableData, .init()) }
            set { hole.animatableData = newValue.first }
        }
        func path(in rect: CGRect) -> Path {
            var p = Path(rect)
            p.addRoundedRect(in: hole, cornerSize: CGSize(width: 10, height: 10))
            return p
        }
    }

    private struct Ripple: View {
        let still: Bool
        @State private var out = false
        var body: some View {
            Circle().strokeBorder(Color.semanticAccent, lineWidth: 3)
                .frame(width: 44, height: 44)
                .scaleEffect(still ? 1 : (out ? 1.3 : 0.2))
                .opacity(out ? 0 : 1)
                .task {
                    // Without motion the ring would be gone in the frame it appears, and the click with it.
                    if still { try? await Task.sleep(for: .milliseconds(400)) }
                    withMotionSafeAnimation(.easeOut(duration: 0.5), reduceMotion: still) { out = true }
                }
        }
    }
}
#endif
