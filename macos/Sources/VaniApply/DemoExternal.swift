import AppKit
import SwiftUI
import UniformTypeIdentifiers
import VaniApplyKit

/// The app's one way out to other apps and to file panels. As shipped each call is the AppKit one it replaces;
/// in a demo nothing leaves: an open or a reveal is noted for the `state` op, and a save goes to `out/`.
@MainActor
enum External {
    @discardableResult
    static func open(_ url: URL) -> Bool {
        guard DemoMode.root == nil else { DemoEvents.shared.note("open", url.absoluteString); return true }
        return NSWorkspace.shared.open(url)
    }

    static func reveal(_ urls: [URL]) {
        guard DemoMode.root == nil else {
            DemoEvents.shared.note("reveal", urls.map(\.lastPathComponent).joined(separator: ", "))
            return
        }
        NSWorkspace.shared.activateFileViewerSelecting(urls)
    }

    /// Where the owner wants `name` saved, or nil when they cancelled.
    static func saveURL(name: String, types: [UTType], configure: (NSSavePanel) -> Void = { _ in }) -> URL? {
        if let demo = DemoMode.root {
            do {
                let url = try demo.exportFile(suggested: name)
                DemoEvents.shared.note("save", url.lastPathComponent)
                return url
            } catch {
                DemoEvents.shared.note("save_failed", String(describing: error))
                return nil
            }
        }
        let panel = NSSavePanel()
        if !types.isEmpty { panel.allowedContentTypes = types }
        panel.nameFieldStringValue = name
        configure(panel)
        return panel.runModal() == .OK ? panel.url : nil
    }

    /// Whether `what` may ask for a file or open a system settings page. Never in a demo, which notes it.
    static func mayPresent(_ what: String) -> Bool {
        guard DemoMode.root != nil else { return true }
        DemoEvents.shared.note("present", what)
        return false
    }
}

/// What the demo kept from leaving the app, newest last, for the `state` op.
@MainActor
final class DemoEvents {
    struct Event: Equatable { let seq: Int; let kind: String; let detail: String }
    static let shared = DemoEvents()
    static let limit = 50
    private(set) var events: [Event] = []
    private var seq = 0

    func note(_ kind: String, _ detail: String) {
        seq += 1
        events.append(Event(seq: seq, kind: kind, detail: String(detail.prefix(300))))
        if events.count > Self.limit { events.removeFirst(events.count - Self.limit) }
    }
}

extension View {
    /// Sends the links inside this view through `External` in a demo; as shipped it adds nothing.
    @ViewBuilder func demoLinks() -> some View {
        if DemoMode.root == nil { self } else {
            environment(\.openURL, OpenURLAction { url in External.open(url); return .handled })
        }
    }
}

/// Share for a posting's link. The system share menu lists the owner's own apps and people, so a demo shows a
/// plain button in its place.
struct PostingShareLink: View {
    let link: URL
    let title: String
    let message: String

    var body: some View {
        if DemoMode.root != nil {
            Button("Share…", systemImage: "square.and.arrow.up") { DemoEvents.shared.note("share", link.absoluteString) }
        } else {
            ShareLink(item: link, subject: Text(title), message: Text(message)) {
                Label("Share…", systemImage: "square.and.arrow.up")
            }
        }
    }
}
