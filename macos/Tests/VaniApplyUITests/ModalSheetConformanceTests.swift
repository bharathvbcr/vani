import Foundation
import XCTest

/// Static conformance guard over `macos/Sources/VaniApply/` ensuring that every `.sheet`
/// presentation uses the shared modal container (`AdaptiveModalSheet` or `AdaptiveSheetContainer`)
/// with a structured `title:` heading, supports Escape dismissal, and keeps the sheet error scope opt-in.
final class ModalSheetConformanceTests: XCTestCase {
    private var sourcesDirectory: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // VaniApplyUITests
            .deletingLastPathComponent() // Tests
            .deletingLastPathComponent() // macos
            .appendingPathComponent("Sources/VaniApply")
    }

    private func loadSources() throws -> [String: String] {
        let dir = sourcesDirectory
        let files = try FileManager.default.contentsOfDirectory(
            at: dir,
            includingPropertiesForKeys: nil
        )
        .filter { $0.pathExtension == "swift" }
        .sorted { $0.lastPathComponent < $1.lastPathComponent }

        var result: [String: String] = [:]
        for file in files {
            result[file.lastPathComponent] = try String(contentsOf: file, encoding: .utf8)
        }
        return result
    }

    /// Indexes every `struct <Name>: View { ... }` across all source files.
    private func indexViewStructs(in sources: [String: String]) throws -> [String: (file: String, body: String)] {
        let regex = try NSRegularExpression(pattern: #"\bstruct\s+([A-Z][A-Za-z0-9_]*)\b[^{]*:\s*[^{]*\bView\b[^{]*\{"#)
        var views: [String: (file: String, body: String)] = [:]

        for (file, content) in sources {
            let ns = content as NSString
            let matches = regex.matches(in: content, range: NSRange(location: 0, length: ns.length))
            for match in matches {
                let name = ns.substring(with: match.range(at: 1))
                let openBrace = match.range.location + match.range.length - 1
                if let body = extractBracedBlock(in: content, startingAt: openBrace) {
                    views[name] = (file: file, body: body)
                }
            }
        }
        return views
    }

    /// Extracts `{ ... }` starting at UTF-16 offset `start` (pointing to `{`), ignoring strings and comments.
    private func extractBracedBlock(in text: String, startingAt start: Int) -> String? {
        let chars = Array(text.utf16)
        guard start < chars.count, chars[start] == UInt16(UnicodeScalar("{").value) else { return nil }

        let lBrace = UInt16(UnicodeScalar("{").value)
        let rBrace = UInt16(UnicodeScalar("}").value)
        let slash = UInt16(UnicodeScalar("/").value)
        let star = UInt16(UnicodeScalar("*").value)
        let newline = UInt16(UnicodeScalar("\n").value)
        let quote = UInt16(UnicodeScalar("\"").value)
        let backslash = UInt16(UnicodeScalar("\\").value)

        var depth = 0
        var i = start
        var inLineComment = false
        var inBlockComment = false
        var inString = false

        while i < chars.count {
            let c = chars[i]
            let next: UInt16? = (i + 1 < chars.count) ? chars[i + 1] : nil

            if inLineComment {
                if c == newline { inLineComment = false }
                i += 1
                continue
            }
            if inBlockComment {
                if c == star, next == slash {
                    inBlockComment = false
                    i += 2
                    continue
                }
                i += 1
                continue
            }
            if inString {
                if c == backslash {
                    i += 2
                    continue
                }
                if c == quote { inString = false }
                i += 1
                continue
            }

            if c == slash, next == slash {
                inLineComment = true
                i += 2
                continue
            }
            if c == slash, next == star {
                inBlockComment = true
                i += 2
                continue
            }
            if c == quote {
                inString = true
                i += 1
                continue
            }
            if c == lBrace {
                depth += 1
            } else if c == rBrace {
                depth -= 1
                if depth == 0 {
                    let ns = text as NSString
                    return ns.substring(with: NSRange(location: start, length: i - start + 1))
                }
            }
            i += 1
        }
        return nil
    }

    /// Finds the opening `{` of the trailing closure belonging to `.sheet(...) { ... }`.
    private func findSheetClosures(in content: String) throws -> [(line: Int, body: String)] {
        let regex = try NSRegularExpression(pattern: #"\.sheet\s*\("#)
        let ns = content as NSString
        let chars = Array(content.utf16)
        let lParen = UInt16(UnicodeScalar("(").value)
        let rParen = UInt16(UnicodeScalar(")").value)
        let lBrace = UInt16(UnicodeScalar("{").value)

        var results: [(line: Int, body: String)] = []
        let matches = regex.matches(in: content, range: NSRange(location: 0, length: ns.length))
        for match in matches {
            let line = ns.substring(to: match.range.location).components(separatedBy: "\n").count
            // Advance from the `(` of `.sheet(` to its matching `)`.
            var i = match.range.location + match.range.length - 1
            var parenDepth = 0
            while i < chars.count {
                if chars[i] == lParen {
                    parenDepth += 1
                } else if chars[i] == rParen {
                    parenDepth -= 1
                    if parenDepth == 0 {
                        i += 1
                        break
                    }
                }
                i += 1
            }
            // Skip whitespace to the trailing closure `{`.
            while i < chars.count && (chars[i] == 32 || chars[i] == 9 || chars[i] == 10 || chars[i] == 13) {
                i += 1
            }
            if i < chars.count, chars[i] == lBrace, let body = extractBracedBlock(in: content, startingAt: i) {
                results.append((line: line, body: body))
            }
        }
        return results
    }

    private func referencedViewNames(in code: String, knownViews: Set<String>) throws -> [String] {
        let regex = try NSRegularExpression(pattern: #"\b([A-Z][A-Za-z0-9_]*)\s*\("#)
        let ns = code as NSString
        let matches = regex.matches(in: code, range: NSRange(location: 0, length: ns.length))
        var found: [String] = []
        var seen: Set<String> = []
        for match in matches {
            let name = ns.substring(with: match.range(at: 1))
            if knownViews.contains(name), !seen.contains(name) {
                seen.insert(name)
                found.append(name)
            }
        }
        return found
    }

    private func usesSharedModalContainer(_ body: String) -> Bool {
        body.contains("AdaptiveModalSheet(") || body.contains("AdaptiveSheetContainer(")
    }

    private func supportsEscapeDismissal(_ body: String) -> Bool {
        body.contains("AdaptiveModalSheet(") || body.contains(".keyboardShortcut(.cancelAction)")
    }

    func testEverySheetCallSiteUsesSharedModalContainerAndEscapeDismissal() throws {
        let sources = try loadSources()
        let views = try indexViewStructs(in: sources)
        let knownViewNames = Set(views.keys)

        var totalSheets = 0
        var violations: [String] = []

        for (file, content) in sources.sorted(by: { $0.key < $1.key }) {
            let closures = try findSheetClosures(in: content)
            for sheet in closures {
                totalSheets += 1
                if usesSharedModalContainer(sheet.body) {
                    if !supportsEscapeDismissal(sheet.body) {
                        violations.append("\(file):\(sheet.line): inline sheet omits .keyboardShortcut(.cancelAction)")
                    }
                    continue
                }

                let initialTargets = try referencedViewNames(in: sheet.body, knownViews: knownViewNames)
                if initialTargets.isEmpty {
                    violations.append("\(file):\(sheet.line): .sheet closure does not render a known modal View using AdaptiveModalSheet or AdaptiveSheetContainer")
                    continue
                }

                // Resolve wrapper views (e.g. ResumeConfirmSheet -> ResumeConfirmContent, RedraftSheet -> RedraftFormView).
                var queue = initialTargets
                var visited: Set<String> = []
                var resolvedLeafCount = 0

                while !queue.isEmpty {
                    let name = queue.removeFirst()
                    guard !visited.contains(name), let view = views[name] else { continue }
                    visited.insert(name)

                    if usesSharedModalContainer(view.body) {
                        resolvedLeafCount += 1
                        if !supportsEscapeDismissal(view.body) {
                            violations.append("\(file):\(sheet.line) -> \(name) (\(view.file)): missing Escape dismissal (.keyboardShortcut(.cancelAction) or AdaptiveModalSheet)")
                        }
                    } else {
                        let nested = try referencedViewNames(in: view.body, knownViews: knownViewNames)
                            .filter { $0 != name && !visited.contains($0) }
                        if nested.isEmpty {
                            violations.append("\(file):\(sheet.line) -> \(name) (\(view.file)): bypasses AdaptiveModalSheet / AdaptiveSheetContainer")
                        } else {
                            queue.append(contentsOf: nested)
                        }
                    }
                }

                if resolvedLeafCount == 0 {
                    violations.append("\(file):\(sheet.line): could not resolve any view using AdaptiveModalSheet or AdaptiveSheetContainer")
                }
            }
        }

        XCTAssertGreaterThanOrEqual(totalSheets, 12, "Expected at least 12 .sheet call sites in VaniApply")
        XCTAssertTrue(violations.isEmpty, "Modal sheet conformance violations:\n" + violations.joined(separator: "\n"))
    }

    func testDuplicatesSheetUsesAdaptiveModalSheetForInlineErrors() throws {
        let sources = try loadSources()
        let duplicates = try XCTUnwrap(sources["DuplicatesSheet.swift"])
        XCTAssertTrue(
            duplicates.contains("AdaptiveModalSheet("),
            "DuplicatesSheet must use AdaptiveModalSheet so merge failures display inline via .sheetErrorScope"
        )
    }

    /// The arguments of every `<name>(...)` call in `body`, parentheses balanced.
    private func callArguments(named name: String, in body: String) -> [String] {
        var results: [String] = []
        var searchFrom = body.startIndex
        let prefix = "\(name)("
        while let range = body.range(of: prefix, range: searchFrom..<body.endIndex) {
            var depth = 1
            var i = range.upperBound
            while i < body.endIndex, depth > 0 {
                if body[i] == "(" { depth += 1 } else if body[i] == ")" { depth -= 1 }
                i = body.index(after: i)
            }
            results.append(String(body[range.upperBound..<i]))
            searchFrom = i
        }
        return results
    }

    /// The arguments of every `AdaptiveModalSheet(...)` call in `body`, parentheses balanced.
    private func adaptiveModalSheetArguments(in body: String) -> [String] {
        callArguments(named: "AdaptiveModalSheet", in: body)
    }

    /// Enforces that `AdaptiveSheetContainer` and `AdaptiveModalSheet` require a structured `title: String`,
    /// render it with `.accessibleHeading(.h1)`, do not accept freeform `@ViewBuilder header:` closures,
    /// and that every call site passes `title:`.
    func testModalSheetsUseStructuredTitleAndRenderH1Heading() throws {
        let sources = try loadSources()
        let views = try indexViewStructs(in: sources)

        let container = try XCTUnwrap(views["AdaptiveSheetContainer"]?.body, "AdaptiveSheetContainer not found")
        XCTAssertTrue(container.contains("let title: String"), "AdaptiveSheetContainer must store a required title: String")
        XCTAssertTrue(container.contains(".accessibleHeading(.h1)"), "AdaptiveSheetContainer must render its title with .accessibleHeading(.h1)")
        XCTAssertFalse(container.contains("@ViewBuilder header:"), "AdaptiveSheetContainer must not accept an untyped @ViewBuilder header: closure")

        let modalSheet = try XCTUnwrap(views["AdaptiveModalSheet"]?.body, "AdaptiveModalSheet not found")
        XCTAssertTrue(modalSheet.contains("let title: String"), "AdaptiveModalSheet must store a required title: String")
        XCTAssertFalse(modalSheet.contains("@ViewBuilder header:"), "AdaptiveModalSheet must not accept an untyped @ViewBuilder header: closure")

        var checkedCalls = 0
        var violations: [String] = []
        for (file, content) in sources.sorted(by: { $0.key < $1.key }) {
            for containerName in ["AdaptiveSheetContainer", "AdaptiveModalSheet"] {
                for args in callArguments(named: containerName, in: content) {
                    checkedCalls += 1
                    if args.range(of: #"\btitle\s*:"#, options: .regularExpression) == nil {
                        violations.append("\(file): \(containerName) call is missing a structured title: argument")
                    }
                }
            }
        }

        XCTAssertGreaterThanOrEqual(checkedCalls, 13, "Expected at least 13 modal sheet container calls in VaniApply")
        XCTAssertTrue(violations.isEmpty, "Structured sheet title violations:\n" + violations.joined(separator: "\n"))
    }

    /// The sheet error scope is opt-in: `AdaptiveModalSheet` installs `.sheetErrorScope` only for a sheet
    /// that passes `error:`. The sheets that never had a scope (Doctor, Retriage, Saved resumes) must not
    /// pass one, or an AppModel failure raised while they are up would vanish into a sheet that never
    /// shows it instead of the main window's alert.
    func testSheetErrorScopeIsOptInAndOnlyScopedSheetsPassAnErrorBinding() throws {
        let sources = try loadSources()
        let views = try indexViewStructs(in: sources)

        let layout = try XCTUnwrap(sources["ResponsiveLayout.swift"])
        let sheet = try XCTUnwrap(views["AdaptiveModalSheet"]?.body, "AdaptiveModalSheet not found")
        XCTAssertFalse(sheet.contains(".sheetErrorScope("),
                       "AdaptiveModalSheet must not install .sheetErrorScope unconditionally")
        XCTAssertTrue(sheet.contains("OptionalSheetErrorScope(error: error)"),
                      "AdaptiveModalSheet must route its scope through OptionalSheetErrorScope")
        // OptionalSheetErrorScope is a ViewModifier, not a View: read it from the file.
        let optionalStart = try XCTUnwrap(layout.range(of: "struct OptionalSheetErrorScope"), "OptionalSheetErrorScope not found")
        let optional = String(layout[optionalStart.lowerBound...].prefix(400))
        XCTAssertTrue(optional.contains("if let error"), "the scope must be installed only when a binding was passed")
        XCTAssertFalse(sheet.contains("@State private var scopedError"),
                       "no private fallback binding: a sheet without error: has no scope to capture into")

        for name in ["DoctorConfirmSheet", "DoctorReportSheet", "RetriageConfirmSheet", "RetriageBatchConfirmSheet", "SavedResumesSheet"] {
            let body = try XCTUnwrap(views[name]?.body, "\(name) not found")
            let calls = adaptiveModalSheetArguments(in: body)
            XCTAssertFalse(calls.isEmpty, "\(name) no longer uses AdaptiveModalSheet")
            for args in calls {
                XCTAssertNil(args.range(of: #"\berror\s*:"#, options: .regularExpression),
                             "\(name) passes error: to AdaptiveModalSheet, so it would start capturing AppModel errors")
            }
        }
        for name in ["AddAnswerSheet", "DuplicatesSheet"] {
            let body = try XCTUnwrap(views[name]?.body, "\(name) not found")
            XCTAssertTrue(adaptiveModalSheetArguments(in: body).contains { $0.range(of: #"\berror\s*:"#, options: .regularExpression) != nil },
                          "\(name) had a sheet error scope and must keep it by passing error:")
        }
    }
}
