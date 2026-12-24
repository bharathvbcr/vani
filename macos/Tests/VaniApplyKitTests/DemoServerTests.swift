#if !MAC_APP_STORE
import Darwin
import XCTest
@testable import VaniApplyKit

final class DemoWireTests: XCTestCase {
    func testParse() throws {
        XCTAssertEqual(try DemoRequest.parse(Data(#"{"id":7,"op":"show","args":{"surface":"jobs"}}"#.utf8)).get(),
                       DemoRequest(id: .number(7), op: "show", args: ["surface": .string("jobs")]))
        XCTAssertEqual(try DemoRequest.parse(Data(#"{"op":"state"}"#.utf8)).get(), DemoRequest(op: "state"))
        for bad in ["", "null", "[]", "{", "{}", #"{"op":""}"#, #"{"op":1}"#, #"{"op":"a","args":[]}"#, #"{"op":"a","x":1}"#, #"{"id":{},"op":"a"}"#,
                    #"{"id":true,"op":"a"}"#, "\u{FF}", String(repeating: "[", count: 5000)] {
            guard case .failure = DemoRequest.parse(Data(bad.utf8)) else { XCTFail(String(bad.prefix(30))); continue }
        }
        guard case let .failure(kept) = DemoRequest.parse(Data(#"{"id":"q","op":"a","args":3}"#.utf8)) else { return XCTFail("args") }
        XCTAssertEqual(kept.id, .string("q"), "the caller can match the error")
    }

    func testReplyKeepsTypes() throws {
        let line = DemoReply.line(id: .number(3), .success(.object(["t": .bool(true), "n": .number(1), "f": .number(0.5), "p": .string("a/b\nc")])))
        XCTAssertEqual(String(decoding: line, as: UTF8.self), #"{"id":3,"ok":true,"result":{"f":0.5,"n":1,"p":"a/b\nc","t":true}}"# + "\n")
    }

    func testLineReader() {
        var r = DemoLineReader(limit: 4)
        XCTAssertEqual(r.feed(Data("ab".utf8)), [])
        XCTAssertEqual(r.feed(Data("c\r\n\n\nd\n".utf8)), [.line(Data("abc".utf8)), .line(Data("d".utf8))])
        XCTAssertEqual(r.feed(Data("12345".utf8)), [.tooLong], "told at once, not at the newline")
        XCTAssertEqual(r.feed(Data("6789012345".utf8)), [], "and once")
        XCTAssertEqual(r.feed(Data("x\nok\n".utf8)), [.line(Data("ok".utf8))])
    }
}

final class DemoServerTests: XCTestCase {
    private final class Client {
        let fd: Int32
        init(_ path: String) throws {
            fd = socket(AF_UNIX, SOCK_STREAM, 0)
            var a = sockaddr_un()
            a.sun_family = sa_family_t(AF_UNIX)
            withUnsafeMutableBytes(of: &a.sun_path) { $0.copyBytes(from: path.utf8) }
            let r = withUnsafePointer(to: &a) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) } }
            guard r == 0 else { throw POSIXError(.init(rawValue: errno)!) }
            var limit = timeval(tv_sec: 10, tv_usec: 0), on: Int32 = 1
            setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &limit, socklen_t(MemoryLayout<timeval>.size))
            setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
        }
        deinit { close(fd) }
        func send(_ s: String) { let d = Data(s.utf8); d.withUnsafeBytes { p in var n = 0; while n < p.count { let w = write(fd, p.baseAddress! + n, p.count - n); if w <= 0 { return }; n += w } } }
        /// The next line, or nil at the end of the stream or after 10 s.
        func line() -> String? {
            var out: [UInt8] = [], b: UInt8 = 0
            while read(fd, &b, 1) == 1 { if b == 0x0A { return String(decoding: out, as: UTF8.self) }; out.append(b) }
            return nil
        }
    }

    private func server(_ path: String, uid: uid_t = getuid(), timeout: TimeInterval = 10) throws -> DemoServer {
        let s = DemoServer(path: path, uid: uid, replyTimeout: timeout) { r in
            if r.op == "hang" { try? await Task.sleep(for: .seconds(60)) }
            if r.op == "slow" { try? await Task.sleep(for: .milliseconds(150)) }
            return r.op == "no" ? .failure(DemoFailure(.badValue, "no")) : .success(.string(r.op))
        }
        try s.start()
        addTeardownBlock { s.stop() }
        return s
    }

    private func path() throws -> String { try DemoModeTests.makeRoot(self).path + "/control.sock" }

    func testRepliesInOrderAndSurvivesBadLines() throws {
        let p = try path()
        _ = try server(p)
        var st = stat()
        XCTAssertEqual(lstat(p, &st), 0)
        XCTAssertEqual(st.st_mode & 0o777, 0o600)
        let c = try Client(p)
        c.send(#"{"id":1,"op":"slow"}"# + "\n" + #"{"id":2,"op":"b"}"# + "\nnot json\n" + #"{"id":3,"op":"no"}"# + "\n")
        XCTAssertEqual(c.line(), #"{"id":1,"ok":true,"result":"slow"}"#)
        XCTAssertEqual(c.line(), #"{"id":2,"ok":true,"result":"b"}"#)
        XCTAssertTrue(c.line()?.contains(#""code":"bad_request""#) == true)
        XCTAssertEqual(c.line(), #"{"code":"bad_value","error":"no","id":3,"ok":false}"#)
        c.send(String(repeating: "x", count: DemoRequest.maxLineBytes + 10) + "\n" + #"{"id":4,"op":"z"}"# + "\n")
        XCTAssertTrue(c.line()?.contains("longer than 65536") == true)
        XCTAssertEqual(c.line(), #"{"id":4,"ok":true,"result":"z"}"#)
    }

    func testAFifthClientIsTurnedAwayUntilOneLeaves() throws {
        let p = try path()
        _ = try server(p)
        var four: [Client] = []
        for _ in 0..<4 { let c = try Client(p); c.send("{\"op\":\"a\"}\n"); XCTAssertNotNil(c.line()); four.append(c) }
        let fifth = try Client(p)
        XCTAssertTrue(fifth.line()?.contains(#""code":"busy""#) == true)
        XCTAssertNil(fifth.line(), "and closed")
        four.removeLast()
        let end = Date().addingTimeInterval(5)
        while Date() < end {
            let c = try Client(p)
            c.send("{\"op\":\"a\"}\n")
            if c.line()?.contains(#""ok":true"#) == true { return }
            usleep(50_000)
        }
        XCTFail("the place was never given back")
    }

    func testAnotherUserIsRefused() throws {
        let p = try path()
        _ = try server(p, uid: getuid() + 1)
        let c = try Client(p)
        XCTAssertTrue(c.line()?.contains(#""code":"not_available""#) == true)
        XCTAssertNil(c.line())
    }

    func testAHandlerThatNeverAnswersTimesOut() throws {
        let p = try path()
        _ = try server(p, timeout: 0.3)
        let c = try Client(p)
        c.send(#"{"id":1,"op":"hang"}"# + "\n" + #"{"id":2,"op":"b"}"# + "\n")
        XCTAssertTrue(c.line()?.contains(#""code":"timeout""#) == true)
        XCTAssertEqual(c.line(), #"{"id":2,"ok":true,"result":"b"}"#)
    }

    func testStaleAndLiveSockets() throws {
        let p = try path()
        // A crashed run's file: bound, never served, its owner gone.
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        var a = sockaddr_un()
        a.sun_family = sa_family_t(AF_UNIX)
        withUnsafeMutableBytes(of: &a.sun_path) { $0.copyBytes(from: p.utf8) }
        XCTAssertEqual(withUnsafePointer(to: &a) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size)) } }, 0)
        close(fd)
        let live = try server(p)
        XCTAssertThrowsError(try DemoServer(path: p) { _ in .success(.null) }.start()) { XCTAssertEqual(($0 as? DemoFailure)?.code, .busy) }
        let c = try Client(p)
        live.stop()
        XCTAssertFalse(FileManager.default.fileExists(atPath: p))
        XCTAssertNil(c.line(), "a client is let go")
        XCTAssertThrowsError(try Client(p))
        _ = try server(p)
    }

    func testAFileThatIsNotASocketIsLeftAlone() throws {
        let p = try path()
        try Data("keep".utf8).write(to: URL(fileURLWithPath: p))
        XCTAssertThrowsError(try DemoServer(path: p) { _ in .success(.null) }.start()) { XCTAssertEqual(($0 as? DemoFailure)?.code, .io) }
        XCTAssertEqual(try String(contentsOfFile: p, encoding: .utf8), "keep")
        XCTAssertThrowsError(try DemoServer(path: "/tmp/" + String(repeating: "x", count: 120)) { _ in .success(.null) }.start())
    }

    func testStopLeavesAnotherServersSocket() throws {
        let p = try path()
        let old = try server(p)
        XCTAssertEqual(unlink(p), 0)
        _ = try server(p)
        old.stop()
        XCTAssertTrue(FileManager.default.fileExists(atPath: p))
    }
}
#endif
