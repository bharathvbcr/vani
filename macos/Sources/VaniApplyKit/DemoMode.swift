import Darwin
import Foundation

/// The folder a demo run lives in: everything the demo app and its children read or write is under it.
public struct DemoRoot: Equatable, Sendable {
    public static let markerName = ".vani-demo"
    /// sockaddr_un.sun_path holds 104 bytes with its NUL.
    public static let maxSocketPathBytes = 103

    public let url: URL

    init(url: URL) { self.url = url }

    public var store: URL { url.appendingPathComponent("store", isDirectory: true) }
    public var config: URL { url.appendingPathComponent("config.json") }
    public var state: URL { url.appendingPathComponent("state", isDirectory: true) }
    public var home: URL { url.appendingPathComponent("home", isDirectory: true) }
    public var vani: URL { url.appendingPathComponent("bin/vani") }
    public var socket: URL { url.appendingPathComponent("control.sock") }
    public var out: URL { url.appendingPathComponent("out", isDirectory: true) }
    /// The app's and its children's temporary files, which would otherwise share folders with the owner's app.
    public var temp: URL { home.appendingPathComponent("tmp", isDirectory: true) }

    /// The path as a root, or why it is not one. The directory and its marker are looked at with lstat, so a
    /// link can never stand in for either.
    public static func validate(path: String, uid: uid_t = getuid()) -> Result<DemoRoot, DemoRefusal> {
        func no(_ why: String) -> Result<DemoRoot, DemoRefusal> { .failure(DemoRefusal(why)) }
        guard path.hasPrefix("/") else { return no("the demo root must be an absolute path") }
        let parts = path.split(separator: "/")
        guard !parts.isEmpty, !parts.contains(".."), !parts.contains("."), !path.utf8.contains(0) else {
            return no("the demo root must be a plain path without . or .. parts")
        }
        let root = DemoRoot(url: URL(fileURLWithPath: "/" + parts.joined(separator: "/"), isDirectory: true))
        let clean = root.url.path
        var st = stat()
        guard lstat(clean, &st) == 0 else { return no("\(clean): \(String(cString: strerror(errno)))") }
        guard st.st_mode & S_IFMT == S_IFDIR else { return no("\(clean) is not a real directory") }
        guard st.st_uid == uid else { return no("\(clean) is not owned by this user") }
        guard st.st_mode & 0o7777 == 0o700 else { return no("\(clean) must have mode 0700") }
        let bytes = root.socket.path.utf8.count
        guard bytes <= maxSocketPathBytes else {
            return no("the control socket path is \(bytes) bytes; macOS allows \(maxSocketPathBytes), so choose a shorter demo root")
        }
        let marker = clean + "/" + markerName
        let fd = open(marker, O_RDONLY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC)
        guard fd >= 0 else { return no("\(marker) is missing or is a link, so this is not a demo root") }
        let file = FileHandle(fileDescriptor: fd, closeOnDealloc: true)
        guard fstat(fd, &st) == 0, st.st_mode & S_IFMT == S_IFREG, st.st_uid == uid else {
            return no("\(marker) is not a regular file owned by this user")
        }
        struct Marker: Decodable { let version: Int }
        guard let data = try? file.read(upToCount: 1025), data.count <= 1024,
              let m = try? JSONDecoder().decode(Marker.self, from: data), m.version == 1 else {
            return no("\(marker) is not {\"version\":1}")
        }
        return .success(root)
    }

    public static func isValidFileName(_ name: String) -> Bool {
        guard let first = name.utf8.first, name.utf8.count <= 64 else { return false }
        func alnum(_ b: UInt8) -> Bool { (0x61...0x7A).contains(b) || (0x30...0x39).contains(b) }
        return alnum(first) && name.utf8.allSatisfy { alnum($0) || $0 == 0x2E || $0 == 0x5F || $0 == 0x2D }
    }

    /// A file in `out/`, which is made when absent and refused when it is a link.
    public func outFile(_ name: String) throws -> URL {
        guard Self.isValidFileName(name) else { throw DemoRefusal("\(name.prefix(80)) is not a valid file name") }
        if mkdir(out.path, 0o700) != 0, errno != EEXIST {
            throw DemoRefusal("cannot make \(out.path): \(String(cString: strerror(errno)))")
        }
        var st = stat()
        guard lstat(out.path, &st) == 0, st.st_mode & S_IFMT == S_IFDIR, st.st_uid == getuid() else {
            throw DemoRefusal("\(out.path) is not a real directory owned by this user")
        }
        return out.appendingPathComponent(name)
    }

    /// Where an export the owner would have named in a save panel goes: the suggested name made safe, with a
    /// number when it is taken, so a demo never overwrites an earlier take.
    public func exportFile(suggested: String) throws -> URL {
        let safe = String(suggested.lowercased().map { c in
            c.isASCII && (c.isLetter || c.isNumber || c == "." || c == "-" || c == "_") ? c : "-"
        }.drop { !$0.isLetter && !$0.isNumber }.prefix(50))
        let base = safe.isEmpty ? "export" : safe
        let ns = base as NSString
        for n in 1...999 {
            let name = n == 1 ? base : ns.deletingPathExtension + "-\(n)" + (ns.pathExtension.isEmpty ? "" : "." + ns.pathExtension)
            let url = try outFile(name)
            var st = stat()
            if lstat(url.path, &st) != 0 { return url }
        }
        throw DemoRefusal("\(out.path) already holds 999 files named \(base)")
    }
}

public struct DemoRefusal: Error, Equatable, CustomStringConvertible, LocalizedError {
    public let description: String
    public init(_ why: String) { description = why }
    public var errorDescription: String? { description }
}

/// Whether this process is the demo app. The one policy every isolation seam asks (`DemoMode.root`): nil means
/// the app behaves exactly as shipped. Decided once from the bundle id and argv, so nothing can turn it on or
/// off later, and compiled out of the Mac App Store build.
public enum DemoMode: Equatable, Sendable {
    case off
    case active(DemoRoot)
    /// The demo bundle without a usable root. It must exit: falling back would show the owner's data.
    case refused(DemoRefusal)

    public static let bundleID = "dev.vbcr.vani.apply.demo"
    public static let argument = "-VaniApplyDemo"

    public static let current: DemoMode = {
        #if MAC_APP_STORE
        return .off
        #else
        return resolve(bundleID: Bundle.main.bundleIdentifier, arguments: CommandLine.arguments)
        #endif
    }()

    /// The root of the running demo, or nil in every other process.
    public static let root: DemoRoot? = { if case let .active(r) = current { r } else { nil } }()

    public static func resolve(bundleID: String?, arguments: [String]) -> DemoMode {
        guard bundleID == Self.bundleID else { return .off }
        let at = arguments.indices.filter { arguments[$0] == argument }
        guard at.count == 1, let i = at.first, i + 1 < arguments.count else {
            return .refused(DemoRefusal("the demo app needs \(argument) <absolute demo root> exactly once"))
        }
        switch DemoRoot.validate(path: arguments[i + 1]) {
        case let .success(root): return .active(root)
        case let .failure(why): return .refused(why)
        }
    }

    /// Ends a demo bundle that has no usable root, before anything is read. Call it first in `main`.
    public static func exitIfRefused() {
        guard case let .refused(why) = current else { return }
        FileHandle.standardError.write(Data("Vani Apply Demo: \(why)\n".utf8))
        exit(78) // EX_CONFIG
    }

    /// What a demo calls its root on screen; vani-demo's shim writes the same (shownRoot in cmd/vani-demo/scrub.go).
    public static let shownRoot = "~/Vani Demo"

    /// `text` as the app may show it. A demo is filmed for the public, and the path of its root or of the home folder
    /// has the owner's name in it. Outside a demo it is the text itself.
    public static func shown(_ text: String, demo: DemoRoot? = root, home: String = NSHomeDirectory()) -> String {
        guard let demo else { return text }
        let path = demo.url.path
        // /tmp and /var are links into /private, and either name can come back from a tool.
        let bare = path.hasPrefix("/private/") ? String(path.dropFirst("/private".count)) : path
        var out = text
        for (long, short) in [("/private" + bare, shownRoot), (bare, shownRoot), (home, "~")] where long.count > 1 {
            out = out.replacingOccurrences(of: long, with: short)
        }
        return out
    }

    /// Starts a demo as a first launch: the app's own settings on this Mac (which filters are on, what was announced)
    /// would otherwise come from the last demo, of whatever root, into the next video. Call it before anything reads
    /// one. Outside a demo it touches nothing.
    public static func startFresh(demo: DemoRoot? = root, defaults: UserDefaults = .standard, domain: String = bundleID) {
        guard demo != nil else { return }
        defaults.removePersistentDomain(forName: domain)
    }

    /// Stands in for every key a demo would read: the shim never spends one, and the Keychain is never asked.
    static let placeholderKey = "demo-placeholder"
}
