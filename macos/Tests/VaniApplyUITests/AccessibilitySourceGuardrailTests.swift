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
            (
                #"\.controlSize\s*\(\s*\.mini\s*\)"#,
                "avoid .controlSize(.mini) on interactive controls (below 24x24pt target size); use .controlSize(.small) with .accessibleHitTarget(minWidth: 24, minHeight: 24)"
            ),
            (
                #"\bProgressView\s*\(\s*\)"#,
                "use AccessibleStatusSpinner or LiveStatusPresenter instead of bare ProgressView()"
            ),
        ]

        let compiledRules = try rules.map { rule in
            (regex: try NSRegularExpression(pattern: rule.pattern), message: rule.message)
        }

        var violations: [String] = []
        for file in swiftFiles where file.lastPathComponent != "AccessibilityControls.swift" {
            let source = try String(contentsOf: file, encoding: .utf8)
            violations.append(contentsOf: Self.scanSource(source, fileName: file.lastPathComponent, regexRules: compiledRules))
        }

        XCTAssertTrue(
            violations.isEmpty,
            "Accessibility guardrail violations in Sources/VaniApply:\n" + violations.joined(separator: "\n")
        )
    }

    func testHiddenLabelPickerAndStepperGuardrailRejectsUnlabeledAndAllowsLabeled() {
        let badPicker = """
        struct S: View {
            var body: some View {
                Picker("Version", selection: $v) {
                    Text("v1").tag(1)
                }
                .labelsHidden()
                .accessibilityIdentifier("studio.versions")
            }
        }
        """
        let badStepper = """
        struct S: View {
            var body: some View {
                Stepper("Length", value: $words, in: 40...400, step: 20)
                    .labelsHidden()
                    .fixedSize()
            }
        }
        """
        let goodControls = """
        struct S: View {
            var body: some View {
                Picker("Version", selection: $v) {
                    Text("v1").tag(1)
                }
                .labelsHidden()
                .accessibilityLabel("Resume version")
                Stepper("Length", value: $words, in: 40...400, step: 20)
                    .labelsHidden()
                    .fixedSize()
                    .accessibilityLabel("Maximum words")
            }
        }
        """

        XCTAssertEqual(Self.hiddenLabelControlViolations(in: badPicker, fileName: "BadPicker.swift").count, 1)
        XCTAssertEqual(Self.hiddenLabelControlViolations(in: badStepper, fileName: "BadStepper.swift").count, 1)
        XCTAssertTrue(Self.hiddenLabelControlViolations(in: goodControls, fileName: "Good.swift").isEmpty)
    }

    func testCombinedContainerWithButtonGuardrailRejectsInteractiveBannerAndAllowsButtonSelfCombine() {
        let badBanner = """
        struct Banner: View {
            var body: some View {
                HStack {
                    Text("Stale")
                    Spacer()
                    Button("Try Again") { reload() }
                }
                .padding(8)
                .accessibilityElement(children: .combine)
            }
        }
        """
        let goodContainedBanner = """
        struct Banner: View {
            var body: some View {
                HStack {
                    VStack {
                        Text("Stale")
                        Text("Detail")
                    }
                    .accessibilityElement(children: .combine)
                    Spacer()
                    Button("Try Again") { reload() }
                }
                .padding(8)
                .accessibleInteractiveBanner()
            }
        }
        """
        let goodButtonSelfCombine = """
        struct Tile: View {
            var body: some View {
                Button(action: open) {
                    VStack {
                        Text("Title")
                        Text("Subtitle")
                    }
                }
                .buttonStyle(.plain)
                .onHover { hovering = $0 }
                .accessibilityElement(children: .combine)
            }
        }
        """

        XCTAssertEqual(Self.combinedInteractiveContainerViolations(in: badBanner, fileName: "BadBanner.swift").count, 1)
        XCTAssertTrue(Self.combinedInteractiveContainerViolations(in: goodContainedBanner, fileName: "GoodBanner.swift").isEmpty)
        XCTAssertTrue(Self.combinedInteractiveContainerViolations(in: goodButtonSelfCombine, fileName: "GoodTile.swift").isEmpty)
    }

    func testFeedbackTargetSizeGuardrailsRejectMiniControlSizeAndUnpaddedPlainDismissButton() throws {
        let miniRule = try NSRegularExpression(pattern: #"\.controlSize\s*\(\s*\.mini\s*\)"#)
        let badSnippet = """
        struct Banner: View {
            var body: some View {
                HStack {
                    Button("Copy") { copy() }
                        .controlSize(.mini)
                    Button(action: dismiss) {
                        Image(systemName: "xmark")
                    }
                    .buttonStyle(.plain)
                }
            }
        }
        """
        let goodSnippet = """
        struct Banner: View {
            var body: some View {
                HStack {
                    Button("Copy") { copy() }
                        .controlSize(.small)
                        .accessibleHitTarget(minWidth: 24, minHeight: 24)
                    AccessibleIconButton(
                        "Dismiss",
                        systemImage: "xmark",
                        minHitTarget: CGSize(width: 24, height: 24),
                        action: dismiss
                    )
                    .buttonStyle(.plain)
                }
            }
        }
        """

        let badViolations = Self.scanSource(
            badSnippet,
            fileName: "BadBanner.swift",
            regexRules: [(regex: miniRule, message: "mini")]
        )
        XCTAssertEqual(badViolations.count, 2, "expected both .controlSize(.mini) and unpadded plain xmark dismiss violations, got \(badViolations)")
        XCTAssertTrue(
            Self.scanSource(
                goodSnippet,
                fileName: "GoodBanner.swift",
                regexRules: [(regex: miniRule, message: "mini")]
            ).isEmpty
        )
    }

    func testHeadingGuardrailRejectsRawHeaderTraitsAndAllowsAccessibleHeading() throws {
        let rules = [
            (
                regex: try NSRegularExpression(pattern: #"\.accessibilityAddTraits\s*\([^)]*\.isHeader[^)]*\)"#),
                message: "use .accessibleHeading(_:) instead of raw .accessibilityAddTraits with .isHeader"
            ),
            (
                regex: try NSRegularExpression(pattern: #"\.accessibilityHeading\s*\("#),
                message: "use .accessibleHeading(_:) instead of raw .accessibilityHeading("
            ),
        ]
        let badRawTrait = """
        struct S: View {
            var body: some View {
                Text("Section")
                    .accessibilityAddTraits(.isHeader)
            }
        }
        """
        let badRawHeading = """
        struct S: View {
            var body: some View {
                Text("Section")
                    .accessibilityHeading(.h2)
            }
        }
        """
        let goodHeading = """
        struct S: View {
            var body: some View {
                Text("Section")
                    .accessibleHeading(.h2)
            }
        }
        """

        XCTAssertEqual(Self.scanSource(badRawTrait, fileName: "BadTrait.swift", regexRules: rules).count, 1)
        XCTAssertEqual(Self.scanSource(badRawHeading, fileName: "BadHeading.swift", regexRules: rules).count, 1)
        XCTAssertTrue(Self.scanSource(goodHeading, fileName: "GoodHeading.swift", regexRules: rules).isEmpty)
    }

    func testSharedHeadingAndSectionCardPrimitivesAreAdopted() throws {
        let sourcesDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/VaniApply")

        let controls = try String(contentsOf: sourcesDir.appendingPathComponent("AccessibilityControls.swift"), encoding: .utf8)
        XCTAssertTrue(controls.contains("func accessibleHeading("), "AccessibilityControls.swift must define .accessibleHeading(_:)")
        XCTAssertTrue(controls.contains("struct AccessibleSectionCard"), "AccessibilityControls.swift must define AccessibleSectionCard")

        for file in ["HomeView.swift", "JobsView.swift", "PipelineView.swift", "ResumeStudioPanels.swift", "ResponsiveLayout.swift"] {
            let source = try String(contentsOf: sourcesDir.appendingPathComponent(file), encoding: .utf8)
            XCTAssertTrue(
                source.contains("AccessibleSectionCard("),
                "\(file) must route its section card or panel helper through AccessibleSectionCard"
            )
        }

        // Insights cards (and Skills to build) go through ScaledAnalyticsCard, which composes
        // AccessibleSectionCard in ResponsiveLayout.swift (checked above).
        for file in ["InsightsView.swift", "SkillsToBuildView.swift"] {
            let source = try String(contentsOf: sourcesDir.appendingPathComponent(file), encoding: .utf8)
            XCTAssertTrue(
                source.contains("ScaledAnalyticsCard("),
                "\(file) must route its analytics cards through ScaledAnalyticsCard"
            )
        }

        let responsive = try String(contentsOf: sourcesDir.appendingPathComponent("ResponsiveLayout.swift"), encoding: .utf8)
        XCTAssertTrue(responsive.contains("struct AdaptiveFormRow"), "ResponsiveLayout.swift must define AdaptiveFormRow")
        XCTAssertTrue(responsive.contains("struct ScaledPopoverContainer"), "ResponsiveLayout.swift must define ScaledPopoverContainer")
        XCTAssertTrue(controls.contains("struct AccessibleStatusSpinner"), "AccessibilityControls.swift must define AccessibleStatusSpinner")
        XCTAssertTrue(controls.contains("struct LiveStatusPresenter"), "AccessibilityControls.swift must define LiveStatusPresenter")

        for file in ["PipelineView.swift", "DraftSheet.swift", "SettingsView.swift", "DoctorViews.swift"] {
            let source = try String(contentsOf: sourcesDir.appendingPathComponent(file), encoding: .utf8)
            XCTAssertTrue(
                source.contains("AdaptiveFormRow("),
                "\(file) must route its form rows through AdaptiveFormRow"
            )
        }

        for file in ["JobsView.swift", "ResumeStudioViews.swift", "AuditView.swift"] {
            let source = try String(contentsOf: sourcesDir.appendingPathComponent(file), encoding: .utf8)
            XCTAssertTrue(
                source.contains("ScaledPopoverContainer("),
                "\(file) must route its popovers through ScaledPopoverContainer"
            )
        }
    }

    func testBareProgressViewGuardrailRejectsRawSpinnerAndAllowsAccessibleWrappers() throws {
        let rule = try NSRegularExpression(pattern: #"\bProgressView\s*\(\s*\)"#)
        let badSnippet = """
        struct S: View {
            var body: some View {
                HStack {
                    ProgressView().controlSize(.small)
                    Text("Loading…")
                }
            }
        }
        """
        let goodSnippet = """
        struct S: View {
            var body: some View {
                VStack {
                    AccessibleStatusSpinner("Loading…")
                    LiveStatusPresenter("Reading status…")
                    ProgressView(value: 0.5, total: 1.0)
                    ProgressView("Loading jobs…")
                }
            }
        }
        """

        XCTAssertEqual(
            Self.scanSource(badSnippet, fileName: "BadSpinner.swift", regexRules: [(regex: rule, message: "spinner")]).count,
            1
        )
        XCTAssertTrue(
            Self.scanSource(goodSnippet, fileName: "GoodSpinner.swift", regexRules: [(regex: rule, message: "spinner")]).isEmpty
        )
    }

    func testUnscaledFixedFrameGuardrailRejectsLiteralsAndAllowsScaledMetrics() {
        let badSnippet = """
        struct S: View {
            var body: some View {
                VStack {
                    Text("Label").frame(width: 196, alignment: .leading)
                    TextField("Words", text: $text).frame(width: 72)
                    ScrollView { Text("List") }.frame(height: 360)
                }
                .frame(width: 340)
            }
        }
        """
        let goodSnippet = """
        struct S: View {
            @ScaledMetric(relativeTo: .body) private var labelWidth: CGFloat = 104
            var body: some View {
                ScaledPopoverContainer(width: 340, maxHeight: 640) {
                    VStack {
                        Text("Label").frame(width: labelWidth, alignment: .leading)
                        TextField("Words", text: $text).scaledFrame(width: 72)
                        Image(systemName: "star").frame(width: 18)
                        Color.clear.frame(width: 1, height: 1)
                    }
                }
            }
        }
        """

        XCTAssertEqual(
            Self.unscaledFixedFrameViolations(in: badSnippet, fileName: "BadFrames.swift").count,
            4
        )
        XCTAssertTrue(
            Self.unscaledFixedFrameViolations(in: goodSnippet, fileName: "GoodFrames.swift").isEmpty
        )
    }

    func testFocusableWithoutFocusRingGuardrailRejectsMissingRingAndAllowsAccessibleFocusRing() {
        let badFocusable = """
        struct Plot: View {
            @FocusState private var isFocused: Bool
            var body: some View {
                Rectangle()
                    .fill(.clear)
                    .focusable(true)
                    .focused($isFocused)
            }
        }
        """
        let goodFocusable = """
        struct Plot: View {
            @FocusState private var isFocused: Bool
            var body: some View {
                Rectangle()
                    .fill(.clear)
                    .focusable(true)
                    .focused($isFocused)
                    .accessibleFocusRing(isFocused: isFocused, cornerRadius: 6)
            }
        }
        """

        XCTAssertEqual(Self.focusableWithoutFocusRingViolations(in: badFocusable, fileName: "BadPlot.swift").count, 1)
        XCTAssertTrue(Self.focusableWithoutFocusRingViolations(in: goodFocusable, fileName: "GoodPlot.swift").isEmpty)
    }

    func testAnalyticsPlainButtonGuardrailRejectsMissingHitTargetAndAllowsAccessibleHitTarget() {
        let badAnalytics = """
        struct Row: View {
            var body: some View {
                Button {
                    select()
                } label: {
                    Text("Role")
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Role")
            }
        }
        """
        let goodAnalytics = """
        struct Row: View {
            var body: some View {
                Button(action: toggle) {
                    Text("Role")
                }
                .buttonStyle(.plain)
                .accessibleHitTarget(minWidth: 24, minHeight: 24)
                .accessibilityLabel("Role")
            }
        }
        """
        let standardButton = """
        struct Bar: View {
            var body: some View {
                Button("Clear Filters") { clear() }
                    .controlSize(.small)
            }
        }
        """

        XCTAssertEqual(Self.analyticsPlainButtonWithoutHitTargetViolations(in: badAnalytics, fileName: "InsightsView.swift").count, 1)
        XCTAssertTrue(Self.analyticsPlainButtonWithoutHitTargetViolations(in: goodAnalytics, fileName: "SkillsToBuildView.swift").isEmpty)
        XCTAssertTrue(Self.analyticsPlainButtonWithoutHitTargetViolations(in: standardButton, fileName: "InsightsView.swift").isEmpty)
    }

    private static let analyticsViewFiles: Set<String> = [
        "InsightsView.swift",
        "SkillsToBuildView.swift",
    ]

    private static func scanSource(
        _ source: String,
        fileName: String,
        regexRules: [(regex: NSRegularExpression, message: String)]
    ) -> [String] {
        let stripped = stripSwiftComments(from: source)
        let nsStripped = stripped as NSString
        let fullRange = NSRange(location: 0, length: nsStripped.length)
        var violations: [String] = []

        for rule in regexRules {
            for match in rule.regex.matches(in: stripped, range: fullRange) {
                let prefix = nsStripped.substring(to: match.range.location)
                let lineNumber = prefix.components(separatedBy: "\n").count
                violations.append("\(fileName):\(lineNumber): \(rule.message)")
            }
        }
        violations.append(contentsOf: hiddenLabelControlViolations(in: stripped, fileName: fileName))
        violations.append(contentsOf: combinedInteractiveContainerViolations(in: stripped, fileName: fileName))
        violations.append(contentsOf: unpaddedPlainDismissButtonViolations(in: stripped, fileName: fileName))
        violations.append(contentsOf: focusableWithoutFocusRingViolations(in: stripped, fileName: fileName))
        if analyticsViewFiles.contains(fileName) {
            violations.append(contentsOf: analyticsPlainButtonWithoutHitTargetViolations(in: stripped, fileName: fileName))
        }
        if fileName != "AccessibilityControls.swift" && fileName != "ResponsiveLayout.swift" {
            violations.append(contentsOf: unscaledFixedFrameViolations(in: stripped, fileName: fileName))
        }
        return violations
    }

    private static let textBearingViewKeywords: [String] = [
        "TextField",
        "SecureField",
        "LabeledContent",
        "ScrollView",
        "Label",
        "Button",
        "Toggle",
        "Picker",
        "VStack",
        "HStack",
        "Form",
        "Group",
        "Text",
    ]

    /// Rejects unscaled fixed `.frame(width:)` or `.frame(height:)` calls on text-bearing controls
    /// and containers outside `AccessibilityControls.swift` and `ResponsiveLayout.swift`.
    private static func unscaledFixedFrameViolations(in stripped: String, fileName: String) -> [String] {
        var scaledMetricNames: Set<String> = []
        if let metricRegex = try? NSRegularExpression(
            pattern: #"@ScaledMetric(?:\s*\([^)]*\))?\s+(?:(?:private|fileprivate|internal)\s+)?var\s+([A-Za-z_][A-Za-z0-9_]*)"#
        ) {
            let ns = stripped as NSString
            for match in metricRegex.matches(in: stripped, range: NSRange(location: 0, length: ns.length)) {
                if match.numberOfRanges > 1 {
                    scaledMetricNames.insert(ns.substring(with: match.range(at: 1)))
                }
            }
        }

        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        var violations: [String] = []
        var i = 0

        while i < chars.count {
            if inString[i] {
                i += 1
                continue
            }
            guard let keyword = matchKeyword(in: chars, at: i, candidates: textBearingViewKeywords) else {
                i += 1
                continue
            }
            var cursor = skipWhitespaceForward(in: chars, from: i + keyword.count)
            guard cursor < chars.count, chars[cursor] == "(" || chars[cursor] == "{" else {
                i += keyword.count
                continue
            }

            if chars[cursor] == "(" {
                guard let closeParen = matchForward(in: chars, openIndex: cursor, open: "(", close: ")", inString: inString) else {
                    i += keyword.count
                    continue
                }
                cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
            }

            // Consume optional trailing closures (including labeled closures such as `label: { ... }`).
            while cursor < chars.count {
                if chars[cursor] == "{" {
                    guard let closeBrace = matchForward(in: chars, openIndex: cursor, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = skipWhitespaceForward(in: chars, from: closeBrace + 1)
                } else if isIdentifierStart(chars[cursor]) {
                    var labelEnd = cursor
                    while labelEnd < chars.count, isIdentifierContinue(chars[labelEnd]) {
                        labelEnd += 1
                    }
                    let afterLabel = skipWhitespaceForward(in: chars, from: labelEnd)
                    if afterLabel < chars.count, chars[afterLabel] == ":" {
                        let braceStart = skipWhitespaceForward(in: chars, from: afterLabel + 1)
                        if braceStart < chars.count, chars[braceStart] == "{",
                           let closeBrace = matchForward(in: chars, openIndex: braceStart, open: "{", close: "}", inString: inString) {
                            cursor = skipWhitespaceForward(in: chars, from: closeBrace + 1)
                            continue
                        }
                    }
                    break
                } else {
                    break
                }
            }

            // Inspect each modifier in this view's chain for unscaled `.frame(width:)` or `.frame(height:)`.
            while cursor < chars.count, chars[cursor] == "." {
                let modDot = cursor
                cursor += 1
                let nameStart = cursor
                guard cursor < chars.count, isIdentifierStart(chars[cursor]) else { break }
                while cursor < chars.count, isIdentifierContinue(chars[cursor]) {
                    cursor += 1
                }
                let modName = String(chars[nameStart..<cursor])
                let afterName = skipWhitespaceForward(in: chars, from: cursor)
                if afterName < chars.count, chars[afterName] == "(" {
                    guard let modClose = matchForward(in: chars, openIndex: afterName, open: "(", close: ")", inString: inString) else {
                        break
                    }
                    if modName == "frame", modClose > afterName + 1 {
                        let args = String(chars[(afterName + 1)..<modClose])
                        if hasUnscaledFixedFrameArgument(args, scaledMetricNames: scaledMetricNames) {
                            let lineNumber = lineNumberAt(index: modDot, in: chars)
                            violations.append(
                                "\(fileName):\(lineNumber): avoid unscaled fixed .frame(width:/height:) on \(keyword); use AdaptiveFormRow, ScaledPopoverContainer, .scaledFrame(...), or @ScaledMetric"
                            )
                        }
                    }
                    cursor = modClose + 1
                }
                let afterArgs = skipWhitespaceForward(in: chars, from: cursor)
                if afterArgs < chars.count, chars[afterArgs] == "{" {
                    guard let modBraceClose = matchForward(in: chars, openIndex: afterArgs, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = modBraceClose + 1
                }
                cursor = skipWhitespaceForward(in: chars, from: cursor)
            }

            i += keyword.count
        }
        return violations
    }

    private static func hasUnscaledFixedFrameArgument(_ args: String, scaledMetricNames: Set<String>) -> Bool {
        guard let regex = try? NSRegularExpression(pattern: #"(?<![A-Za-z0-9_])(width|height)\s*:\s*([^,)]+)"#) else {
            return false
        }
        let ns = args as NSString
        let matches = regex.matches(in: args, range: NSRange(location: 0, length: ns.length))
        for match in matches {
            guard match.numberOfRanges > 2 else { continue }
            let rawValue = ns.substring(with: match.range(at: 2)).trimmingCharacters(in: .whitespacesAndNewlines)
            if rawValue == "nil" || rawValue.contains(".infinity") || rawValue.contains("geo.size") {
                continue
            }
            if scaledMetricNames.contains(rawValue) {
                continue
            }
            if rawValue.range(of: #"^[0-9]+(\.[0-9]+)?$"#, options: .regularExpression) != nil {
                return true
            }
            if rawValue.range(of: #"^[A-Z][A-Za-z0-9_]*\.[A-Za-z_][A-Za-z0-9_]*$"#, options: .regularExpression) != nil {
                return true
            }
        }
        return false
    }

    private static func matchKeyword(in chars: [Character], at index: Int, candidates: [String]) -> String? {
        if index > 0, isIdentifierContinue(chars[index - 1]) || chars[index - 1] == "." {
            return nil
        }
        for keyword in candidates {
            let kChars = Array(keyword)
            if index + kChars.count <= chars.count,
               Array(chars[index..<(index + kChars.count)]) == kChars {
                let end = index + kChars.count
                if end == chars.count || !isIdentifierContinue(chars[end]) {
                    return keyword
                }
            }
        }
        return nil
    }

    /// Rejects raw `Button(...) { Image(systemName: "xmark...") } ... .buttonStyle(.plain)` without `.accessibleHitTarget(`.
    private static func unpaddedPlainDismissButtonViolations(in stripped: String, fileName: String) -> [String] {
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let target: [Character] = Array("Button")
        var violations: [String] = []
        var i = 0

        while i + target.count <= chars.count {
            if inString[i]
                || (i > 0 && (isIdentifierContinue(chars[i - 1]) || chars[i - 1] == "."))
                || Array(chars[i..<(i + target.count)]) != target {
                i += 1
                continue
            }
            let afterKeyword = i + target.count
            if afterKeyword < chars.count, isIdentifierContinue(chars[afterKeyword]) {
                i += target.count
                continue
            }

            var cursor = skipWhitespaceForward(in: chars, from: afterKeyword)
            if cursor < chars.count, chars[cursor] == "(" {
                guard let closeParen = matchForward(in: chars, openIndex: cursor, open: "(", close: ")", inString: inString) else {
                    i += target.count
                    continue
                }
                cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
            }

            let closuresStart = cursor
            while cursor < chars.count {
                if chars[cursor] == "{" {
                    guard let closeBrace = matchForward(in: chars, openIndex: cursor, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = skipWhitespaceForward(in: chars, from: closeBrace + 1)
                    // Consume labeled trailing closure (e.g. `label: { ... }`)
                    if cursor < chars.count, isIdentifierStart(chars[cursor]) {
                        var labelEnd = cursor
                        while labelEnd < chars.count, isIdentifierContinue(chars[labelEnd]) {
                            labelEnd += 1
                        }
                        let afterLabel = skipWhitespaceForward(in: chars, from: labelEnd)
                        if afterLabel < chars.count, chars[afterLabel] == ":" {
                            cursor = skipWhitespaceForward(in: chars, from: afterLabel + 1)
                            continue
                        }
                    }
                } else {
                    break
                }
            }
            let closuresEnd = cursor

            let chainStart = cursor
            while cursor < chars.count, chars[cursor] == "." {
                cursor += 1
                guard cursor < chars.count, isIdentifierStart(chars[cursor]) else { break }
                while cursor < chars.count, isIdentifierContinue(chars[cursor]) {
                    cursor += 1
                }
                let afterName = skipWhitespaceForward(in: chars, from: cursor)
                if afterName < chars.count, chars[afterName] == "(" {
                    guard let modClose = matchForward(in: chars, openIndex: afterName, open: "(", close: ")", inString: inString) else {
                        break
                    }
                    cursor = modClose + 1
                }
                let afterArgs = skipWhitespaceForward(in: chars, from: cursor)
                if afterArgs < chars.count, chars[afterArgs] == "{" {
                    guard let modBraceClose = matchForward(in: chars, openIndex: afterArgs, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = modBraceClose + 1
                }
                cursor = skipWhitespaceForward(in: chars, from: cursor)
            }

            if closuresEnd > closuresStart, cursor > chainStart {
                let bodyText = String(chars[closuresStart..<closuresEnd])
                let chainText = String(chars[chainStart..<cursor])
                if bodyText.range(of: #"\bImage\s*\(\s*systemName\s*:\s*"xmark[^"]*"\s*\)"#, options: .regularExpression) != nil,
                   chainText.range(of: #"\.buttonStyle\s*\(\s*\.plain\s*\)"#, options: .regularExpression) != nil,
                   bodyText.range(of: #"\.accessibleHitTarget\s*\("#, options: .regularExpression) == nil,
                   chainText.range(of: #"\.accessibleHitTarget\s*\("#, options: .regularExpression) == nil {
                    let lineNumber = lineNumberAt(index: i, in: chars)
                    violations.append("\(fileName):\(lineNumber): do not use an unpadded plain xmark Button; use AccessibleIconButton(..., minHitTarget: CGSize(width: 24, height: 24))")
                }
            }

            i += target.count
        }
        return violations
    }

    /// Rejects `Picker` or `Stepper` modifier chains that call `.labelsHidden()` without `.accessibilityLabel(...)`.
    private static func hiddenLabelControlViolations(in stripped: String, fileName: String) -> [String] {
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        var violations: [String] = []
        var i = 0

        while i < chars.count {
            if inString[i] {
                i += 1
                continue
            }
            guard let keyword = matchControlKeyword(in: chars, at: i) else {
                i += 1
                continue
            }
            let afterKeyword = skipWhitespaceForward(in: chars, from: i + keyword.count)
            guard afterKeyword < chars.count, chars[afterKeyword] == "(" else {
                i += keyword.count
                continue
            }
            guard let closeParen = matchForward(in: chars, openIndex: afterKeyword, open: "(", close: ")", inString: inString) else {
                i += keyword.count
                continue
            }

            var cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
            // Consume optional trailing closure(s) (e.g. Picker(...) { ... } or label: { ... })
            while cursor < chars.count {
                if chars[cursor] == "{" {
                    guard let closeBrace = matchForward(in: chars, openIndex: cursor, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = skipWhitespaceForward(in: chars, from: closeBrace + 1)
                } else {
                    break
                }
            }

            let chainStart = cursor
            while cursor < chars.count, chars[cursor] == "." {
                cursor += 1
                guard cursor < chars.count, isIdentifierStart(chars[cursor]) else { break }
                while cursor < chars.count, isIdentifierContinue(chars[cursor]) {
                    cursor += 1
                }
                let afterName = skipWhitespaceForward(in: chars, from: cursor)
                if afterName < chars.count, chars[afterName] == "(" {
                    guard let modClose = matchForward(in: chars, openIndex: afterName, open: "(", close: ")", inString: inString) else {
                        break
                    }
                    cursor = modClose + 1
                }
                let afterArgs = skipWhitespaceForward(in: chars, from: cursor)
                if afterArgs < chars.count, chars[afterArgs] == "{" {
                    guard let modBraceClose = matchForward(in: chars, openIndex: afterArgs, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = modBraceClose + 1
                }
                cursor = skipWhitespaceForward(in: chars, from: cursor)
            }

            if cursor > chainStart {
                let chain = String(chars[chainStart..<cursor])
                if chain.range(of: #"\.labelsHidden\s*\(\s*\)"#, options: .regularExpression) != nil,
                   chain.range(of: #"\.accessibilityLabel\s*\("#, options: .regularExpression) == nil {
                    let lineNumber = lineNumberAt(index: i, in: chars)
                    violations.append("\(fileName):\(lineNumber): \(keyword) with .labelsHidden() must attach an explicit .accessibilityLabel(...)")
                }
            }

            i += keyword.count
        }
        return violations
    }

    /// Rejects `.accessibilityElement(children: .combine)` on any view container whose `{ ... }` body contains `Button(`.
    private static func combinedInteractiveContainerViolations(in stripped: String, fileName: String) -> [String] {
        guard let combineRegex = try? NSRegularExpression(pattern: #"\.accessibilityElement\s*\(\s*children\s*:\s*\.combine\s*\)"#) else {
            return []
        }
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let nsStripped = stripped as NSString
        let matches = combineRegex.matches(in: stripped, range: NSRange(location: 0, length: nsStripped.length))
        var violations: [String] = []

        for match in matches {
            let matchStart = utf16OffsetToCharIndex(match.range.location, in: stripped)
            if matchStart < inString.count, inString[matchStart] { continue }

            var cursor = skipWhitespaceBackward(in: chars, from: matchStart - 1)
            var containerOpenBrace: Int?
            var containerCloseBrace: Int?

            while cursor >= 0 {
                if chars[cursor] == ")" {
                    guard let openParen = matchBackward(in: chars, closeIndex: cursor, open: "(", close: ")", inString: inString) else { break }
                    let idEnd = skipWhitespaceBackward(in: chars, from: openParen - 1)
                    guard idEnd >= 0 else { break }
                    let idStart = identifierStartBackward(in: chars, from: idEnd)
                    let beforeId = skipWhitespaceBackward(in: chars, from: idStart - 1)
                    if beforeId >= 0, chars[beforeId] == "." {
                        cursor = skipWhitespaceBackward(in: chars, from: beforeId - 1)
                        continue
                    }
                    break
                } else if chars[cursor] == "}" {
                    guard let openBrace = matchBackward(in: chars, closeIndex: cursor, open: "{", close: "}", inString: inString) else { break }
                    var head = skipWhitespaceBackward(in: chars, from: openBrace - 1)
                    if head >= 0, chars[head] == ")" {
                        guard let openParen = matchBackward(in: chars, closeIndex: head, open: "(", close: ")", inString: inString) else { break }
                        head = skipWhitespaceBackward(in: chars, from: openParen - 1)
                    }
                    if head >= 0 {
                        let idStart = identifierStartBackward(in: chars, from: head)
                        let beforeId = skipWhitespaceBackward(in: chars, from: idStart - 1)
                        if beforeId >= 0, chars[beforeId] == "." {
                            cursor = skipWhitespaceBackward(in: chars, from: beforeId - 1)
                            continue
                        }
                    }
                    containerOpenBrace = openBrace
                    containerCloseBrace = cursor
                    break
                } else {
                    break
                }
            }

            if let open = containerOpenBrace, let close = containerCloseBrace, open + 1 < close {
                if containsButtonCall(in: chars, range: (open + 1)..<close, inString: inString) {
                    let lineNumber = lineNumberAt(index: matchStart, in: chars)
                    violations.append("\(fileName):\(lineNumber): do not apply .accessibilityElement(children: .combine) to a view containing Button(; use .accessibleInteractiveBanner() or .accessibilityElement(children: .contain)")
                }
            }
        }
        return violations
    }

    /// Rejects `.focusable(...)` modifier chains that do not attach `.accessibleFocusRing(...)`.
    private static func focusableWithoutFocusRingViolations(in stripped: String, fileName: String) -> [String] {
        guard let focusableRegex = try? NSRegularExpression(pattern: #"\.focusable\s*\("#) else {
            return []
        }
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let nsStripped = stripped as NSString
        let matches = focusableRegex.matches(in: stripped, range: NSRange(location: 0, length: nsStripped.length))
        var violations: [String] = []

        for match in matches {
            let matchStart = utf16OffsetToCharIndex(match.range.location, in: stripped)
            if matchStart < inString.count, inString[matchStart] { continue }

            // Walk backward across preceding modifiers in the same chain.
            var chainStart = matchStart
            var back = skipWhitespaceBackward(in: chars, from: matchStart - 1)
            while back >= 0 {
                if chars[back] == ")" {
                    guard let openParen = matchBackward(in: chars, closeIndex: back, open: "(", close: ")", inString: inString) else { break }
                    let idEnd = skipWhitespaceBackward(in: chars, from: openParen - 1)
                    guard idEnd >= 0 else { break }
                    let idStart = identifierStartBackward(in: chars, from: idEnd)
                    let beforeId = skipWhitespaceBackward(in: chars, from: idStart - 1)
                    if beforeId >= 0, chars[beforeId] == "." {
                        chainStart = beforeId
                        back = skipWhitespaceBackward(in: chars, from: beforeId - 1)
                        continue
                    }
                    break
                } else if chars[back] == "}" {
                    guard let openBrace = matchBackward(in: chars, closeIndex: back, open: "{", close: "}", inString: inString) else { break }
                    var head = skipWhitespaceBackward(in: chars, from: openBrace - 1)
                    if head >= 0, chars[head] == ")" {
                        guard let openParen = matchBackward(in: chars, closeIndex: head, open: "(", close: ")", inString: inString) else { break }
                        head = skipWhitespaceBackward(in: chars, from: openParen - 1)
                    }
                    if head >= 0 {
                        let idStart = identifierStartBackward(in: chars, from: head)
                        let beforeId = skipWhitespaceBackward(in: chars, from: idStart - 1)
                        if beforeId >= 0, chars[beforeId] == "." {
                            chainStart = beforeId
                            back = skipWhitespaceBackward(in: chars, from: beforeId - 1)
                            continue
                        }
                    }
                    break
                } else {
                    break
                }
            }

            // Walk forward across `.focusable(...)` and all subsequent modifiers in the chain.
            var cursor = matchStart
            while cursor < chars.count, chars[cursor] == "." {
                cursor += 1
                guard cursor < chars.count, isIdentifierStart(chars[cursor]) else { break }
                while cursor < chars.count, isIdentifierContinue(chars[cursor]) {
                    cursor += 1
                }
                let afterName = skipWhitespaceForward(in: chars, from: cursor)
                if afterName < chars.count, chars[afterName] == "(" {
                    guard let modClose = matchForward(in: chars, openIndex: afterName, open: "(", close: ")", inString: inString) else {
                        break
                    }
                    cursor = modClose + 1
                }
                let afterArgs = skipWhitespaceForward(in: chars, from: cursor)
                if afterArgs < chars.count, chars[afterArgs] == "{" {
                    guard let modBraceClose = matchForward(in: chars, openIndex: afterArgs, open: "{", close: "}", inString: inString) else {
                        break
                    }
                    cursor = modBraceClose + 1
                }
                cursor = skipWhitespaceForward(in: chars, from: cursor)
            }

            let chain = String(chars[chainStart..<min(cursor, chars.count)])
            if chain.range(of: #"\.accessibleFocusRing\s*\("#, options: .regularExpression) == nil {
                let lineNumber = lineNumberAt(index: matchStart, in: chars)
                violations.append("\(fileName):\(lineNumber): .focusable(...) must attach .accessibleFocusRing(isFocused:) so keyboard focus is visible")
            }
        }
        return violations
    }

    /// Rejects `.buttonStyle(.plain)` buttons in analytics views that omit `.accessibleHitTarget(...)`.
    private static func analyticsPlainButtonWithoutHitTargetViolations(in stripped: String, fileName: String) -> [String] {
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let target: [Character] = Array("Button")
        var violations: [String] = []
        var i = 0

        while i + target.count <= chars.count {
            if inString[i] {
                i += 1
                continue
            }
            if (i == 0 || (!isIdentifierContinue(chars[i - 1]) && chars[i - 1] != ".")),
               Array(chars[i..<(i + target.count)]) == target {
                let afterName = i + target.count
                if afterName < chars.count && isIdentifierContinue(chars[afterName]) {
                    i += 1
                    continue
                }

                var cursor = skipWhitespaceForward(in: chars, from: afterName)
                guard cursor < chars.count, chars[cursor] == "(" || chars[cursor] == "{" else {
                    i += target.count
                    continue
                }

                if chars[cursor] == "(" {
                    guard let closeParen = matchForward(in: chars, openIndex: cursor, open: "(", close: ")", inString: inString) else {
                        i += target.count
                        continue
                    }
                    cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
                }

                // Consume trailing closure(s), including `label: { ... }`.
                while cursor < chars.count {
                    if chars[cursor] == "{" {
                        guard let closeBrace = matchForward(in: chars, openIndex: cursor, open: "{", close: "}", inString: inString) else {
                            break
                        }
                        cursor = skipWhitespaceForward(in: chars, from: closeBrace + 1)
                    } else if isIdentifierStart(chars[cursor]) {
                        var labelEnd = cursor
                        while labelEnd < chars.count, isIdentifierContinue(chars[labelEnd]) {
                            labelEnd += 1
                        }
                        let afterLabel = skipWhitespaceForward(in: chars, from: labelEnd)
                        if afterLabel < chars.count, chars[afterLabel] == ":" {
                            let braceStart = skipWhitespaceForward(in: chars, from: afterLabel + 1)
                            if braceStart < chars.count, chars[braceStart] == "{",
                               let closeBrace = matchForward(in: chars, openIndex: braceStart, open: "{", close: "}", inString: inString) {
                                cursor = skipWhitespaceForward(in: chars, from: closeBrace + 1)
                                continue
                            }
                        }
                        break
                    } else {
                        break
                    }
                }

                let bodyEnd = cursor
                let chainStart = cursor
                while cursor < chars.count, chars[cursor] == "." {
                    cursor += 1
                    guard cursor < chars.count, isIdentifierStart(chars[cursor]) else { break }
                    while cursor < chars.count, isIdentifierContinue(chars[cursor]) {
                        cursor += 1
                    }
                    let afterMod = skipWhitespaceForward(in: chars, from: cursor)
                    if afterMod < chars.count, chars[afterMod] == "(" {
                        guard let modClose = matchForward(in: chars, openIndex: afterMod, open: "(", close: ")", inString: inString) else {
                            break
                        }
                        cursor = modClose + 1
                    }
                    let afterArgs = skipWhitespaceForward(in: chars, from: cursor)
                    if afterArgs < chars.count, chars[afterArgs] == "{" {
                        guard let modBraceClose = matchForward(in: chars, openIndex: afterArgs, open: "{", close: "}", inString: inString) else {
                            break
                        }
                        cursor = modBraceClose + 1
                    }
                    cursor = skipWhitespaceForward(in: chars, from: cursor)
                }

                if cursor > chainStart {
                    let chain = String(chars[chainStart..<cursor])
                    let buttonBody = String(chars[i..<bodyEnd])
                    let isPlain = chain.range(of: #"\.buttonStyle\s*\(\s*(\.plain|PlainButtonStyle\s*\(\s*\))\s*\)"#, options: .regularExpression) != nil
                    if isPlain,
                       chain.range(of: #"\.accessibleHitTarget\s*\("#, options: .regularExpression) == nil,
                       buttonBody.range(of: #"\.accessibleHitTarget\s*\("#, options: .regularExpression) == nil {
                        let lineNumber = lineNumberAt(index: i, in: chars)
                        violations.append("\(fileName):\(lineNumber): plain Button in analytics view must attach .accessibleHitTarget(...) to meet 24pt minimum target size")
                    }
                }

                i += target.count
                continue
            }
            i += 1
        }
        return violations
    }

    private static func containsButtonCall(in chars: [Character], range: Range<Int>, inString: [Bool]) -> Bool {
        let target: [Character] = Array("Button")
        var i = range.lowerBound
        while i + target.count <= range.upperBound {
            if !inString[i],
               (i == 0 || (!isIdentifierContinue(chars[i - 1]) && chars[i - 1] != ".")),
               Array(chars[i..<(i + target.count)]) == target {
                let after = skipWhitespaceForward(in: chars, from: i + target.count)
                if after < range.upperBound, chars[after] == "(" || chars[after] == "{" {
                    return true
                }
            }
            i += 1
        }
        return false
    }

    private static func matchControlKeyword(in chars: [Character], at index: Int) -> String? {
        if index > 0, isIdentifierContinue(chars[index - 1]) || chars[index - 1] == "." {
            return nil
        }
        for keyword in ["Picker", "Stepper"] {
            let kChars = Array(keyword)
            if index + kChars.count <= chars.count,
               Array(chars[index..<(index + kChars.count)]) == kChars {
                let end = index + kChars.count
                if end == chars.count || !isIdentifierContinue(chars[end]) {
                    return keyword
                }
            }
        }
        return nil
    }

    private static func stringLiteralMask(for chars: [Character]) -> [Bool] {
        var mask = Array(repeating: false, count: chars.count)
        var i = 0
        var inString = false
        while i < chars.count {
            let c = chars[i]
            if inString {
                mask[i] = true
                if c == "\\" && i + 1 < chars.count {
                    mask[i + 1] = true
                    i += 2
                    continue
                }
                if c == "\"" {
                    inString = false
                }
                i += 1
            } else {
                if c == "\"" {
                    inString = true
                    mask[i] = true
                }
                i += 1
            }
        }
        return mask
    }

    private static func matchForward(in chars: [Character], openIndex: Int, open: Character, close: Character, inString: [Bool]) -> Int? {
        var depth = 0
        var i = openIndex
        while i < chars.count {
            if !inString[i] {
                if chars[i] == open { depth += 1 }
                else if chars[i] == close {
                    depth -= 1
                    if depth == 0 { return i }
                }
            }
            i += 1
        }
        return nil
    }

    private static func matchBackward(in chars: [Character], closeIndex: Int, open: Character, close: Character, inString: [Bool]) -> Int? {
        var depth = 0
        var i = closeIndex
        while i >= 0 {
            if !inString[i] {
                if chars[i] == close { depth += 1 }
                else if chars[i] == open {
                    depth -= 1
                    if depth == 0 { return i }
                }
            }
            i -= 1
        }
        return nil
    }

    private static func skipWhitespaceForward(in chars: [Character], from index: Int) -> Int {
        var i = index
        while i < chars.count, chars[i].isWhitespace { i += 1 }
        return i
    }

    private static func skipWhitespaceBackward(in chars: [Character], from index: Int) -> Int {
        var i = index
        while i >= 0, chars[i].isWhitespace { i -= 1 }
        return i
    }

    private static func identifierStartBackward(in chars: [Character], from index: Int) -> Int {
        var i = index
        while i >= 0, isIdentifierContinue(chars[i]) { i -= 1 }
        return i + 1
    }

    private static func isIdentifierStart(_ c: Character) -> Bool {
        c == "_" || c.isLetter
    }

    private static func isIdentifierContinue(_ c: Character) -> Bool {
        c == "_" || c.isLetter || c.isNumber
    }

    private static func lineNumberAt(index: Int, in chars: [Character]) -> Int {
        var line = 1
        let upper = min(index, chars.count)
        for i in 0..<upper where chars[i] == "\n" {
            line += 1
        }
        return line
    }

    private static func utf16OffsetToCharIndex(_ utf16Offset: Int, in string: String) -> Int {
        let utf16Index = string.utf16.index(string.utf16.startIndex, offsetBy: utf16Offset)
        return string.distance(from: string.startIndex, to: utf16Index)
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
