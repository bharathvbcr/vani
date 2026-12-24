#if !MAC_APP_STORE
import Darwin
import Foundation

/// The demo app's control socket: newline-delimited JSON over a Unix stream socket that only this user can
/// open. One thread accepts, one per client reads a line, waits for its reply and writes it, so a client's
/// replies keep the order of its requests.
public final class DemoServer: @unchecked Sendable {
    public typealias Handler = @Sendable (DemoRequest) async -> Result<DemoValue, DemoFailure>

    public static let maxClients = 4
    /// The last resort for a handler that never answers (a wedged main thread); every op has its own, shorter limit.
    public static let replyTimeout: TimeInterval = 180
    private static let pollMilliseconds: Int32 = 100

    private let path: String
    private let uid: uid_t
    private let replyTimeout: TimeInterval
    private let handler: Handler
    private let lock = NSLock()
    private var listener: Int32 = -1
    private var inode: ino_t = 0
    private var clients = 0
    private var stopping = false
    private let threads = DispatchGroup()

    /// `uid` is the only peer served; tests pass another to see one refused.
    public init(path: String, uid: uid_t = getuid(), replyTimeout: TimeInterval = DemoServer.replyTimeout, handler: @escaping Handler) {
        self.path = path
        self.uid = uid
        self.replyTimeout = replyTimeout
        self.handler = handler
    }

    /// Binds and serves. A socket file nobody answers on is a crashed run's and is replaced; one that answers
    /// belongs to a live demo, and anything that is not a socket is left alone.
    public func start() throws {
        guard path.utf8.count <= DemoRoot.maxSocketPathBytes else {
            throw DemoFailure(.io, "the control socket path is \(path.utf8.count) bytes; macOS allows \(DemoRoot.maxSocketPathBytes)")
        }
        try clearStale()
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw Self.posix("socket") }
        var addr = Self.address(path)
        guard withUnsafePointer(to: &addr, { p in
            p.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }) == 0 else {
            let e = Self.posix("bind \(path)")
            close(fd)
            throw e
        }
        var st = stat()
        guard chmod(path, 0o600) == 0, lstat(path, &st) == 0, listen(fd, 8) == 0,
              fcntl(fd, F_SETFD, FD_CLOEXEC) == 0, fcntl(fd, F_SETFL, O_NONBLOCK) == 0 else {
            let e = Self.posix("listen \(path)")
            close(fd)
            unlink(path)
            throw e
        }
        lock.withLock { listener = fd; inode = st.st_ino; stopping = false }
        spawn("vani-demo-accept") { [self] in accepting(fd) }
    }

    /// Stops serving, waits (bounded) for the threads, and removes the socket file if it is still ours.
    public func stop() {
        let (fd, ours) = lock.withLock { () -> (Int32, ino_t) in
            let r = (listener, inode)
            stopping = true
            listener = -1
            return r
        }
        guard fd >= 0 else { return }
        var st = stat()
        if lstat(path, &st) == 0, st.st_ino == ours, st.st_mode & S_IFMT == S_IFSOCK { unlink(path) }
        _ = threads.wait(timeout: .now() + 2)
        close(fd)
    }

    private var isStopping: Bool { lock.withLock { stopping } }

    private func clearStale() throws {
        var st = stat()
        guard lstat(path, &st) == 0 else { return }
        guard st.st_mode & S_IFMT == S_IFSOCK, st.st_uid == getuid() else {
            throw DemoFailure(.io, "\(path) exists and is not this user's socket")
        }
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw Self.posix("socket") }
        defer { close(fd) }
        var addr = Self.address(path)
        let r = withUnsafePointer(to: &addr) { p in
            p.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) }
        }
        guard r != 0 else { throw DemoFailure(.busy, "another demo app is already serving \(path)") }
        guard errno == ECONNREFUSED else { throw Self.posix("connect \(path)") }
        guard unlink(path) == 0 else { throw Self.posix("unlink \(path)") }
    }

    private func spawn(_ name: String, _ body: @escaping @Sendable () -> Void) {
        threads.enter()
        let t = Thread { [threads] in body(); threads.leave() }
        t.name = name
        t.start()
    }

    private func accepting(_ fd: Int32) {
        while !isStopping {
            var p = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            guard poll(&p, 1, Self.pollMilliseconds) > 0 else { continue }
            let c = accept(fd, nil, nil)
            guard c >= 0 else { usleep(10_000); continue }
            var on: Int32 = 1
            var limit = timeval(tv_sec: 5, tv_usec: 0)
            _ = setsockopt(c, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
            _ = setsockopt(c, SOL_SOCKET, SO_SNDTIMEO, &limit, socklen_t(MemoryLayout<timeval>.size))
            _ = fcntl(c, F_SETFD, FD_CLOEXEC)
            // An accepted socket inherits O_NONBLOCK here, which would make a long reply fail part way.
            _ = fcntl(c, F_SETFL, 0)
            var peer = uid_t.max, group = gid_t.max
            guard getpeereid(c, &peer, &group) == 0, peer == uid else {
                _ = Self.send(c, DemoReply.line(id: .null, .failure(DemoFailure(.notAvailable, "this socket serves only its own user"))))
                close(c)
                continue
            }
            let admitted = lock.withLock { () -> Bool in
                guard clients < Self.maxClients else { return false }
                clients += 1
                return true
            }
            guard admitted else {
                _ = Self.send(c, DemoReply.line(id: .null, .failure(DemoFailure(.busy, "at most \(Self.maxClients) clients at once"))))
                close(c)
                continue
            }
            spawn("vani-demo-client") { [self] in
                serve(c)
                close(c)
                lock.withLock { clients -= 1 }
            }
        }
    }

    private func serve(_ fd: Int32) {
        var reader = DemoLineReader()
        var chunk = [UInt8](repeating: 0, count: 16 * 1024)
        while !isStopping {
            var p = pollfd(fd: fd, events: Int16(POLLIN), revents: 0)
            let ready = poll(&p, 1, Self.pollMilliseconds)
            if ready == 0 || (ready < 0 && errno == EINTR) { continue }
            let n = read(fd, &chunk, chunk.count)
            if n < 0, errno == EINTR { continue }
            guard n > 0 else { return }
            for item in reader.feed(Data(chunk[..<n])) {
                guard Self.send(fd, answer(item)) else { return }
            }
        }
    }

    private func answer(_ item: DemoLineReader.Item) -> Data {
        guard case let .line(line) = item else {
            return DemoReply.line(id: .null, .failure(DemoFailure(.badRequest, "the line is longer than \(DemoRequest.maxLineBytes) bytes")))
        }
        switch DemoRequest.parse(line) {
        case let .failure(bad):
            return DemoReply.line(id: bad.id, .failure(DemoFailure(.badRequest, bad.message)))
        case let .success(request):
            let box = ReplyBox()
            let task = Task { [handler] in box.fill(await handler(request)) }
            let end = Date().addingTimeInterval(replyTimeout)
            while Date() < end {
                if let r = box.wait(seconds: 0.1) { return DemoReply.line(id: request.id, r) }
                if isStopping { break }
            }
            task.cancel()
            return DemoReply.line(id: request.id, .failure(DemoFailure(.timeout, "\(request.op) did not answer in time")))
        }
    }

    private static func send(_ fd: Int32, _ data: Data) -> Bool {
        data.withUnsafeBytes { raw in
            var sent = 0
            while sent < raw.count {
                let n = write(fd, raw.baseAddress! + sent, raw.count - sent)
                if n < 0, errno == EINTR { continue }
                guard n > 0 else { return false }
                sent += n
            }
            return true
        }
    }

    private static func address(_ path: String) -> sockaddr_un {
        var a = sockaddr_un()
        a.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &a.sun_path) { $0.copyBytes(from: path.utf8.prefix(DemoRoot.maxSocketPathBytes)) }
        return a
    }

    private static func posix(_ what: String) -> DemoFailure { DemoFailure(.io, "\(what): \(String(cString: strerror(errno)))") }

    private final class ReplyBox: @unchecked Sendable {
        private let ready = DispatchSemaphore(value: 0)
        private let lock = NSLock()
        private var value: Result<DemoValue, DemoFailure>?
        func fill(_ v: Result<DemoValue, DemoFailure>) { lock.withLock { value = v }; ready.signal() }
        func wait(seconds: TimeInterval) -> Result<DemoValue, DemoFailure>? {
            _ = ready.wait(timeout: .now() + seconds)
            return lock.withLock { value }
        }
    }
}
#endif
