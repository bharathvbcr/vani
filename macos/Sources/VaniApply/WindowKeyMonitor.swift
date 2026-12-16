import AppKit
import SwiftUI

/// Where keyboard focus sits in a window, for the app's own key shortcuts: they yield to a focused
/// text input (its own Select All, Undo and Escape) and to an attached sheet.
enum WindowKeyFocus {
    /// `NSWindow` is not `Sendable`. The pointer is read only inside the synchronous main-actor
    /// hop, and only the two Bools come back. The event keeps the window alive for that hop.
    static func of(_ window: NSWindow?) -> (textEditing: Bool, sheet: Bool) {
        let bits = window.map { Int(bitPattern: Unmanaged.passUnretained($0).toOpaque()) } ?? 0
        return MainActor.assumeIsolated {
            guard bits != 0, let raw = UnsafeMutableRawPointer(bitPattern: bits) else { return (false, false) }
            let window = Unmanaged<NSWindow>.fromOpaque(raw).takeUnretainedValue()
            let responder = window.firstResponder
            return (responder is NSTextView || responder is NSTextField, window.attachedSheet != nil)
        }
    }
}

/// A key-down monitor installed only while this view is in a window. The monitor is app-wide, so it
/// acts only on its own window's events. `match` reads the event and names the action; a matched
/// event is consumed and `perform` runs on the main actor. An unmatched event passes through.
struct WindowKeyDownMonitor<Action: Sendable>: NSViewRepresentable {
    var match: (NSEvent) -> Action?
    var perform: (Action) -> Void

    func makeCoordinator() -> Coordinator { Coordinator() }

    func makeNSView(context: Context) -> NSView {
        let view = Hook()
        view.onWindow = { context.coordinator.sync(window: $0) }
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        context.coordinator.box.match = match
        context.coordinator.box.perform = perform
        context.coordinator.sync(window: nsView.window)
    }

    static func dismantleNSView(_ nsView: NSView, coordinator: Coordinator) {
        coordinator.remove()
    }

    final class Hook: NSView {
        var onWindow: ((NSWindow?) -> Void)?
        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            onWindow?(window)
        }
    }

    final class Coordinator {
        let box = Box()
        var monitor: Any?

        func sync(window: NSWindow?) {
            box.window = window
            guard window != nil, monitor == nil else {
                if window == nil { remove() }
                return
            }
            let box = box
            monitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { event in
                box.handle(event)
            }
        }

        func remove() {
            if let monitor { NSEvent.removeMonitor(monitor) }
            monitor = nil
            box.window = nil
        }
    }

    /// Main-thread only: a local event monitor runs on the main thread, and SwiftUI updates the box there.
    final class Box: @unchecked Sendable {
        nonisolated(unsafe) weak var window: NSWindow?
        var match: (NSEvent) -> Action? = { _ in nil }
        var perform: (Action) -> Void = { _ in }

        func handle(_ event: NSEvent) -> NSEvent? {
            guard event.window === window, let action = match(event) else { return event }
            let perform = perform
            // The monitor is already on the main thread.
            MainActor.assumeIsolated { perform(action) }
            return nil
        }
    }
}
