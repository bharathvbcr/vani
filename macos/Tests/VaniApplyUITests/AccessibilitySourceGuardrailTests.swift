import Foundation
import XCTest

/// Static source guardrails for accessibility: scans Sources/VaniApply for raw SwiftUI calls that bypass the
/// accessible wrappers in AccessibilityControls.swift. It reads files only (no window, no AX trust), so it lives
/// outside the window classes (scripts/test.sh WINDOW_TESTS) and runs in every default `scripts/test.sh` pass.
final class AccessibilitySourceGuardrailTests: XCTestCase {
    func testSourceAccessibilityGuardrails() throws {
        let sourcesDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/VaniApply")

        let swiftFiles = try FileManager.default
            .contentsOfDirectory(at: sourcesDir, includingPropertiesForKeys: nil)
            .filter { $0.pathExtension == "swift" }
            .sorted { $0.lastPathComponent < $1.lastPathComponent }

        XCTAssertFalse(swiftFiles.isEmpty, "expected Swift sources in \(sourcesDir.path)")

        let rules: [(pattern: String, message: String)] = [
            (
                #"\.accessibilityAddTraits\s*\([^)]*\.isSelected[^)]*\)"#,
                "use .accessibilitySelectable(_:) instead of raw .accessibilityAddTraits with .isSelected"
            ),
            (
                #"\bTextEditor\s*\("#,
                "use AccessibleTextEditor instead of bare TextEditor("
            ),
            (
                #"\bwithAnimation\s*[\(\{]"#,
                "use withMotionSafeAnimation instead of raw withAnimation"
            ),
            (
                #"\.animation\s*\("#,
                "use .motionSafeAnimation(_:value:) instead of raw .animation("
            ),
        ]

        let compiledRules = try rules.map { rule in
            (regex: try NSRegularExpression(pattern: rule.pattern), message: rule.message)
        }

        var violations: [String] = []
        for file in swiftFiles where file.lastPathComponent != "AccessibilityControls.swift" {
            let source = try String(contentsOf: file, encoding: .utf8)
            let stripped = Self.stripSwiftComments(from: source)
            let nsStripped = stripped as NSString
            let fullRange = NSRange(location: 0, length: nsStripped.length)

            for rule in compiledRules {
                for match in rule.regex.matches(in: stripped, range: fullRange) {
                    let prefix = nsStripped.substring(to: match.range.location)
                    let lineNumber = prefix.components(separatedBy: "\n").count
                    violations.append("\(file.lastPathComponent):\(lineNumber): \(rule.message)")
                }
            }
        }

        XCTAssertTrue(
            violations.isEmpty,
            "Accessibility guardrail violations in Sources/VaniApply:\n" + violations.joined(separator: "\n")
        )
    }

    /// Strips `//` and `/* ... */` comments while preserving newlines and string literals
    /// so line numbers remain accurate and doc comments do not trigger false positives.
    private static func stripSwiftComments(from source: String) -> String {
        let chars = Array(source)
        var out = ""
        out.reserveCapacity(source.count)
        var i = 0
        var inString = false
        var inLineComment = false
        var blockCommentDepth = 0

        while i < chars.count {
            let c = chars[i]
            let next: Character? = i + 1 < chars.count ? chars[i + 1] : nil

            if inLineComment {
                if c == "\n" {
                    inLineComment = false
                    out.append(c)
                }
                i += 1
                continue
            }

            if blockCommentDepth > 0 {
                if c == "/" && next == "*" {
                    blockCommentDepth += 1
                    i += 2
                } else if c == "*" && next == "/" {
                    blockCommentDepth -= 1
                    i += 2
                } else {
                    if c == "\n" { out.append(c) }
                    i += 1
                }
                continue
            }

            if inString {
                out.append(c)
                if c == "\\" && next != nil {
                    out.append(next!)
                    i += 2
                    continue
                }
                if c == "\"" {
                    inString = false
                }
                i += 1
                continue
            }

            if c == "/" && next == "/" {
                inLineComment = true
                i += 2
                continue
            }
            if c == "/" && next == "*" {
                blockCommentDepth = 1
                i += 2
                continue
            }
            if c == "\"" {
                inString = true
            }
            out.append(c)
            i += 1
        }
        return out
    }
}
