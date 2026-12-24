import AppKit
import VaniApplyKit

/// What a demo can drive right now. Views mount their surfaces, controls, actions and anchors here through the
/// modifiers in DemoSeam.swift; state that lives in a model is registered once by `DemoWiring`.
/// `current` is nil in every normal run, and then no modifier does anything.
@MainActor
final class DemoRegistry {
    /// Set once, before the first view is built, when the process is a demo. Tests set their own.
    static var current: DemoRegistry?

    struct Surface {
        var isOpen: () -> Bool
        /// Returns false when it cannot open now; nil when something else has to open it.
        var open: (() throws -> Bool)?
        var close: (() -> Void)?
    }

    struct Control {
        var get: () -> DemoValue
        /// Throws `DemoFailure(.badValue, …)` and changes nothing for a value it does not take.
        var set: (DemoValue) throws -> Void
        /// The values a choice takes now, when they depend on the data.
        var options: (() -> [String])?
        /// The value `get` gives back once `set` took this one, when it is not the same: a list set as text reads back
        /// trimmed and in order.
        var canonical: ((DemoValue) -> DemoValue)?
    }

    enum Entry {
        case surface(Surface)
        case control(Control)
        /// Nil while its button is disabled: `act` then answers `not_available`. One registered by a model
        /// stays and throws the reason instead.
        case action((() throws -> Void)?)
        case anchor(DemoProbeView)
    }

    /// Identifies one mounted view, so an old view leaving after its replacement arrived takes only its own entry.
    final class Token {}

    private struct Key: Hashable { let kind: Int; let id: String }
    private var entries: [Key: [(token: ObjectIdentifier, entry: Entry)]] = [:]

    private static func key(_ entry: Entry, _ id: String) -> Key {
        switch entry {
        case .surface: Key(kind: 0, id: id)
        case .control: Key(kind: 1, id: id)
        case .action: Key(kind: 2, id: id)
        case .anchor: Key(kind: 3, id: id)
        }
    }

    func mount(_ id: String, _ entry: Entry, _ token: Token) {
        let k = Self.key(entry, id), t = ObjectIdentifier(token)
        var list = entries[k] ?? []
        if let i = list.firstIndex(where: { $0.token == t }) { list[i].entry = entry } else { list.append((t, entry)) }
        entries[k] = list
    }

    /// Refreshes what a mounted view captured. Does nothing for one that is not mounted.
    func update(_ id: String, _ entry: Entry, _ token: Token) {
        let k = Self.key(entry, id), t = ObjectIdentifier(token)
        guard let i = entries[k]?.firstIndex(where: { $0.token == t }) else { return }
        entries[k]?[i].entry = entry
    }

    func unmount(_ token: Token) {
        let t = ObjectIdentifier(token)
        for (k, list) in entries {
            let kept = list.filter { $0.token != t }
            if kept.count != list.count { entries[k] = kept.isEmpty ? nil : kept }
        }
    }

    private func last(_ kind: Int, _ id: String) -> Entry? { entries[Key(kind: kind, id: id)]?.last?.entry }

    func surface(_ id: String) -> Surface? { if case let .surface(s)? = last(0, id) { s } else { nil } }
    func control(_ id: String) -> Control? { if case let .control(c)? = last(1, id) { c } else { nil } }
    func action(_ id: String) -> (() throws -> Void)? { if case let .action(a)? = last(2, id) { a } else { nil } }
    /// The newest anchor that is in a window: a list may hold the same id in several rows.
    func anchor(_ id: String) -> DemoProbeView? {
        for e in (entries[Key(kind: 3, id: id)] ?? []).reversed() {
            if case let .anchor(p) = e.entry, p.window != nil { return p }
        }
        return nil
    }

    /// Where `probe` is on screen: with the others of its group when it is one of several rows.
    func place(_ probe: DemoProbeView) -> NSRect? {
        guard probe.group else { return probe.visibleScreenRect }
        var all: NSRect?
        for e in entries[Key(kind: 3, id: probe.id)] ?? [] {
            if case let .anchor(p) = e.entry, p.group, p.window === probe.window, let r = p.visibleScreenRect { all = all?.union(r) ?? r }
        }
        return all
    }

    /// Every id mounted, for tests.
    var mountedIDs: Set<String> { Set(entries.keys.map(\.id)) }
}

/// Marks a view's place on screen. It draws nothing, takes no clicks and is not an accessibility element.
final class DemoProbeView: NSView {
    var id = "" { didSet { if oldValue != id { remount() } } }
    /// One of the rows that are a place together.
    var group = false
    private let token = DemoRegistry.Token()

    override func hitTest(_ point: NSPoint) -> NSView? { nil }
    override func isAccessibilityElement() -> Bool { false }

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        // Before the window is first ordered in, so it never starts out in Stage Manager's strip.
        #if !MAC_APP_STORE
        if let window, DemoRegistry.current != nil { DemoStage.keep(window) }
        #endif
        remount()
    }

    private func remount() {
        DemoRegistry.current?.unmount(token)
        if window != nil, !id.isEmpty { DemoRegistry.current?.mount(id, .anchor(self), token) }
    }

    /// The part of the view not scrolled away or clipped. AppKit's `visibleRect` alone reaches past the bounds of a
    /// view that does not clip.
    var seenRect: NSRect {
        let r = visibleRect.intersection(bounds)
        return r.isNull ? .zero : r
    }

    /// `seenRect` in screen coordinates; nil when nothing of the view is on screen.
    var visibleScreenRect: NSRect? {
        guard let window else { return nil }
        let r = seenRect
        guard r.width >= 1, r.height >= 1 else { return nil }
        return window.convertToScreen(convert(r, to: nil))
    }

    /// The scroll view a region marks: the one behind it that covers the same place best.
    var regionScrollView: NSScrollView? {
        guard let root = window?.contentView else { return nil }
        let mine = convert(bounds, to: nil)
        var best: (NSScrollView, CGFloat)?
        var queue: [NSView] = [root]
        while let v = queue.popLast() {
            if let s = v as? NSScrollView, !s.isHiddenOrHasHiddenAncestor {
                let f = s.convert(s.bounds, to: nil), both = f.intersection(mine)
                let union = f.width * f.height + mine.width * mine.height - both.width * both.height
                let score = both.isNull || union <= 0 ? 0 : both.width * both.height / union
                if score > (best?.1 ?? 0.2) { best = (s, score) }
            }
            queue.append(contentsOf: v.subviews)
        }
        return best?.0
    }
}
