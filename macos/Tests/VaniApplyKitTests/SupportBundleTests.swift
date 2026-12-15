import Foundation
import XCTest
@testable import VaniApplyKit

/// `vani support bundle --json --out PATH`: the client's call and the reply it decodes
/// (cmd/vani/supportcmd.go supportBundleReply). The bundle itself is the file vani wrote.

private func fakeSupportVani(_ t: XCTestCase, reply: String, status: Int32 = 0) throws -> URL {
    let url = try tempDir(t).appendingPathComponent("vani")
    let script = """
    #!/bin/sh
    echo "$*|$VANI_STATE_DIR" >> "$(dirname "$0")/calls.txt"
    cat <<'EOF'
    \(reply)
    EOF
    exit \(status)
    """
    try Data(script.utf8).write(to: url)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    return url
}

final class SupportBundleTests: XCTestCase {
    func testClientAsksForTheBundleAndDecodesThePathReply() throws {
        let reply = #"{"version":1,"path":"/tmp/out.json","bytes":2048,"warnings":["free text withheld"]}"#
        let vani = try fakeSupportVani(self, reply: reply)
        let got = try PipelineClient(vaniBinary: vani, configPath: "/tmp/c.json", stateDir: "/tmp/state").supportBundle(outPath: "/tmp/out.json")
        XCTAssertEqual(got, SupportBundleReply(version: 1, path: "/tmp/out.json", bytes: 2048, warnings: ["free text withheld"]))
        let seen = try String(contentsOf: vani.deletingLastPathComponent().appendingPathComponent("calls.txt"), encoding: .utf8)
        XCTAssertEqual(seen, "support bundle --json --out /tmp/out.json|/tmp/state\n")
    }

    /// Without warnings the key is absent; a reply that also carries the bundle still decodes.
    func testReplyWithoutWarningsOrWithAnEchoedBundleDecodes() throws {
        let plain = try JobsClient.decoder.decode(SupportBundleReply.self, from: Data(#"{"version":1,"path":"/p","bytes":9}"#.utf8))
        XCTAssertNil(plain.warnings)
        let echoed = try JobsClient.decoder.decode(SupportBundleReply.self, from: Data(#"{"version":1,"bytes":9,"bundle":{"version":1}}"#.utf8))
        XCTAssertNil(echoed.path)
        XCTAssertEqual(echoed.bytes, 9)
    }

    /// An older vani without the command, or one that refuses, is an error and never a saved file.
    func testAnOldOrRefusingVaniIsAnError() throws {
        let old = try fakeSupportVani(self, reply: "vani: unknown command \"support\"", status: 2)
        XCTAssertThrowsError(try PipelineClient(vaniBinary: old, configPath: nil, stateDir: "/tmp/s").supportBundle(outPath: "/tmp/o.json"))
        let bad = try fakeSupportVani(self, reply: "not json")
        XCTAssertThrowsError(try PipelineClient(vaniBinary: bad, configPath: nil, stateDir: "/tmp/s").supportBundle(outPath: "/tmp/o.json"))
    }
}
