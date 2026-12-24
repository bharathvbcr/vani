#if !MAC_APP_STORE
import AppKit

/// Keeps the demo's windows where they are while the person at the machine works in other apps.
///
/// An app that is not in front normally loses its place: Stage Manager shrinks its windows into the strip, a change of
/// Space or a full-screen app leaves them behind, Mission Control moves them. AppKit reports none of it: the window's
/// `frame` stays the same while the window server shows a thumbnail elsewhere, or nothing, and that is what a recording
/// would film. So a demo window joins every Space and stage. While the app is not in front it also lies one level
/// below ordinary windows, so that being everywhere never covers anyone's work.
@MainActor
enum DemoStage {
    static let behavior: NSWindow.CollectionBehavior = [.canJoinAllSpaces, .canJoinAllApplications, .fullScreenAuxiliary, .stationary, .participatesInCycle]
    static let behind = NSWindow.Level(rawValue: NSWindow.Level.normal.rawValue - 1)

    /// Once, when the app has started. When the app in front goes away macOS hands the front, and the keyboard, to
    /// another one, and what a person was typing would go into the demo; only an app that prohibits it is left out. It
    /// also has no Dock icon, and only such an app has its windows in another app's full-screen Space.
    static func begin() { NSApp.setActivationPolicy(.prohibited) }

    /// To the front, as an ordinary app, because someone asked for it. It lasts until they turn to another app.
    static func comeForward() {
        NSApp.setActivationPolicy(.regular)
        NSApp.activate(ignoringOtherApps: true)
    }

    private static let kept = NSHashTable<NSWindow>.weakObjects()
    private static var observers: [any NSObjectProtocol] = []

    /// For the windows a person could close: a sheet, a popover or a child panel goes where its parent goes.
    static func keep(_ window: NSWindow) {
        guard window.styleMask.contains(.closable), !window.isSheet else { return }
        window.collectionBehavior = behavior
        window.canHide = false // "Hide Others" in another app would end a recording
        window.level = level(active: NSApp.isActive)
        kept.add(window)
        guard observers.isEmpty else { return }
        for (name, active) in [(NSApplication.didBecomeActiveNotification, true), (NSApplication.didResignActiveNotification, false)] {
            observers.append(NotificationCenter.default.addObserver(forName: name, object: nil, queue: nil) { _ in
                MainActor.assumeIsolated {
                    for w in kept.allObjects { w.level = level(active: active) }
                    if !active { begin() }
                }
            })
        }
    }

    static func level(active: Bool) -> NSWindow.Level { active ? .normal : behind }

    /// Why the window server does not show the window at `frame` (in its own coordinates), or nil when it does. An app
    /// may ask about its own windows without any permission. Safe on any thread.
    nonisolated static func misplaced(_ number: CGWindowID, _ frame: CGRect) -> String? {
        guard let info = (CGWindowListCopyWindowInfo([.optionIncludingWindow], number) as? [[String: Any]])?.first,
              let bounds = (info[kCGWindowBounds as String] as? NSDictionary).flatMap({ CGRect(dictionaryRepresentation: $0) })
        else { return "the window server does not have the window" }
        return misplaced(shown: bounds, onScreen: info[kCGWindowIsOnscreen as String] as? Bool ?? false, frame: frame)
    }

    nonisolated static func misplaced(shown: CGRect, onScreen: Bool, frame: CGRect) -> String? {
        guard onScreen else { return "the window is off the screen: on another Space, minimized or hidden" }
        let off = max(abs(shown.minX - frame.minX), abs(shown.minY - frame.minY), abs(shown.width - frame.width), abs(shown.height - frame.height))
        guard off > 2 else { return nil }
        func text(_ r: CGRect) -> String { "\(Int(r.width))x\(Int(r.height)) at \(Int(r.minX)),\(Int(r.minY))" }
        return "the window is shown \(text(shown)) instead of \(text(frame)), as Stage Manager and Mission Control do"
    }

    /// AppKit counts up from the bottom of the first screen, the window server down from its top.
    static func global(_ r: CGRect) -> CGRect {
        let top = NSScreen.screens.first?.frame.maxY ?? 0
        return CGRect(x: r.minX, y: top - r.maxY, width: r.width, height: r.height)
    }
}
#endif
