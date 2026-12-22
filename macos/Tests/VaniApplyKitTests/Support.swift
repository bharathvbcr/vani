import Foundation
import XCTest
@testable import VaniApplyKit

/// A fresh directory per test, removed afterwards. Never the real App Group container.
/// Bytes written to stderr while `body` runs. Restores the previous descriptor even when `body` throws.
func captureStderr(_ body: () throws -> Void) throws -> String {
    fflush(stderr)
    let pipe = Pipe()
    let saved = dup(STDERR_FILENO)
    guard saved >= 0 else { throw NSError(domain: "captureStderr", code: 1) }
    defer { close(saved) }
    guard dup2(pipe.fileHandleForWriting.fileDescriptor, STDERR_FILENO) >= 0 else {
        throw NSError(domain: "captureStderr", code: 2)
    }
    var thrown: Error?
    do { try body() } catch { thrown = error }
    fflush(stderr)
    _ = dup2(saved, STDERR_FILENO)
    try pipe.fileHandleForWriting.close()
    let data = pipe.fileHandleForReading.readDataToEndOfFile()
    if let thrown { throw thrown }
    return String(decoding: data, as: UTF8.self)
}

func tempDir(_ t: XCTestCase) throws -> URL {
    let url = FileManager.default.temporaryDirectory.appendingPathComponent("vani-apply-tests-\(UUID().uuidString)")
    try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
    t.addTeardownBlock { try? FileManager.default.removeItem(at: url) }
    return url
}

func answerJSON(_ key: String, kind: String = "text", value: [Any] = ["v"], labels: [Any]? = nil,
                extra: [String: Any] = [:]) -> [String: Any] {
    var a: [String: Any] = [
        "key": key, "labels": labels ?? [key], "kind": kind, "value": value, "sensitivity": "standard",
        "signatures": [], "uses": 1, "fills": 0, "updatedAt": "2026-10-18T00:00:00.000Z", "review": false,
    ]
    for (k, v) in extra { a[k] = v }
    return a
}

func bankJSON(_ answers: [[String: Any]], settings: [String: Any]? = nil, version: Any = 1) -> [String: Any] {
    var dict: [String: Any] = [:]
    for a in answers { dict[a["key"] as! String] = a }
    var b: [String: Any] = ["version": version, "answers": dict]
    if let settings { b["settings"] = settings }
    return b
}

func answer(_ key: String, _ value: String = "v") -> Answer {
    Answer(key: key, labels: [key], kind: .text, value: [value], sensitivity: .standard, signatures: [],
           uses: 1, fills: 0, updatedAt: "2026-10-18T00:00:00.000Z", review: false)
}

/// Shell preamble for fake `vani` binaries in tests so `vani config models` returns the
/// provider routing table matching `$VANI_CONFIG` (or exits 1 when missing/oversized/malformed).
let fakeConfigModelsShell = #"""
if [ "$1" = "config" ] && [ "$2" = "models" ]; then
  [ -n "$VANI_CONFIG" ] && [ -f "$VANI_CONFIG" ] || exit 1
  [ "$(wc -c < "$VANI_CONFIG")" -le 1048576 ] || exit 1
  /usr/bin/plutil -convert json -o /dev/null "$VANI_CONFIG" >/dev/null 2>&1 || exit 1
  dp=$(/usr/bin/plutil -extract decide.provider raw -o - "$VANI_CONFIG" 2>/dev/null || echo openrouter)
  [ -n "$dp" ] || dp=openrouter
  lp=$(/usr/bin/plutil -extract llm.provider raw -o - "$VANI_CONFIG" 2>/dev/null || echo "")
  lm=$(/usr/bin/plutil -extract llm.model raw -o - "$VANI_CONFIG" 2>/dev/null || echo "")
  printf '{"decision":{"provider":"%s","model":"liquid/d1.2-ultra","choices":[{"id":"openrouter","label":"Liquid (OpenRouter)","model":"liquid/d1.2-ultra","host":"openrouter.ai","keychain_service":"openrouter-api-key","key_envs":["OPENROUTER_API_KEY"]},{"id":"subq","label":"SubQ Snap","model":"subq-snap-1.2","host":"api.subq.ai","keychain_service":"subq-api-key","key_envs":["SUBQ_API_KEY"]},{"id":"gemini","label":"Gemini Decision (AI Studio)","model":"gemini-decision-1","host":"generativelanguage.googleapis.com","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"]}]},"llm":{"provider":"%s","model":"%s","triage_model":"%s","choices":[{"id":"anthropic","label":"Claude (Manvi)","models":[{"id":"claude-opus-5-5","label":"Claude Opus 5.5"},{"id":"claude-sonnet-5-5","label":"Claude Sonnet 5.5"}]},{"id":"gemini","label":"Google AI Studio","keychain_service":"gemini-api-key","key_envs":["GEMINI_API_KEY","GOOGLE_API_KEY"],"models":[{"id":"gemini-4-hydrogen","label":"Gemini 4 Hydrogen"}]}]}}\n' "$dp" "$lp" "$lm" "$lm"
  exit 0
fi
"""#

/// A fake `vani` binary that answers `config models` from `$VANI_CONFIG`.
func fakeConfigModelsVani(_ t: XCTestCase) throws -> URL {
    let url = try tempDir(t).appendingPathComponent("vani")
    try Data("#!/bin/sh\n\(fakeConfigModelsShell)\nexit 1\n".utf8).write(to: url)
    try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: url.path)
    return url
}

