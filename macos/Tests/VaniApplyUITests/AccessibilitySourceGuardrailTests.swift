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

    func testSemanticContrastGuardrailRejectsRawColorsAndAllowsSemanticTokens() {
        let badSource = """
        struct StatusView: View {
            var body: some View {
                VStack {
                    Text("Warning").foregroundStyle(.orange)
                    Text("Saved").foregroundStyle(.green)
                    Text("Error").foregroundColor(.red)
                    Text("Meta").foregroundStyle(.tertiary)
                    Text("Badge").foregroundStyle(ok ? Color.teal : Color.red)
                }
            }
        }
        """
        let goodSource = """
        struct StatusView: View {
            var body: some View {
                VStack {
                    Text("Warning").foregroundStyle(.warning)
                    Text("Saved").foregroundStyle(.healthy)
                    Text("Error").foregroundStyle(.problem)
                    Text("Meta").foregroundStyle(.secondary)
                    Text("Badge").semanticForeground(.info)
                }
            }
        }
        """

        let badViolations = Self.semanticContrastViolations(in: badSource, fileName: "BadStatusView.swift")
        XCTAssertGreaterThanOrEqual(badViolations.count, 5, "expected violations for raw .orange/.green/.red/.teal/.tertiary foregrounds")
        XCTAssertTrue(Self.semanticContrastViolations(in: goodSource, fileName: "GoodStatusView.swift").isEmpty)
        XCTAssertTrue(Self.semanticContrastViolations(in: badSource, fileName: "VaniChrome.swift").isEmpty)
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

        for file in [
            "HomeView.swift",
            "JobsView.swift",
            "PipelineView.swift",
            "ResumeStudioPanels.swift",
            "ResponsiveLayout.swift",
            "ApplyKitView.swift",
            "ResumeViews.swift",
            "RetriageViews.swift",
            "RetriageBatchViews.swift",
        ] {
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

        let auditSource = Self.stripSwiftComments(
            from: try String(contentsOf: sourcesDir.appendingPathComponent("AuditView.swift"), encoding: .utf8)
        )
        let auditHeadingChecks: [(label: String, pattern: String)] = [
            (
                "Draw options popover title",
                #"Text\("Draw options"\)[^\n]*\s*\.accessibleHeading\(\s*\.h2\s*\)"#
            ),
            (
                "Message status title",
                #"Text\(title\)[^\n]*\s*\.accessibleHeading\(\s*\.h1\s*\)"#
            ),
            (
                "Done status title",
                #"Text\("Audit done"\)[^\n]*\s*\.accessibleHeading\(\s*\.h1\s*\)"#
            ),
        ]
        for check in auditHeadingChecks {
            XCTAssertNotNil(
                auditSource.range(of: check.pattern, options: .regularExpression),
                "AuditView.swift must attach .accessibleHeading(_:) to the \(check.label)"
            )
        }
    }

    func testSharedNonColorStatusPrimitivesAreAdopted() throws {
        let sourcesDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/VaniApply")

        let controls = try String(contentsOf: sourcesDir.appendingPathComponent("AccessibilityControls.swift"), encoding: .utf8)
        XCTAssertTrue(controls.contains("struct AccessibleSelectionChip"), "AccessibilityControls.swift must define AccessibleSelectionChip")
        XCTAssertTrue(controls.contains("struct AccessibleStatusBadge"), "AccessibilityControls.swift must define AccessibleStatusBadge")

        let jobStages = try String(contentsOf: sourcesDir.appendingPathComponent("JobStageViews.swift"), encoding: .utf8)
        XCTAssertTrue(jobStages.contains("JobStageViews.activeSymbol"), "JobStageRow must render a non-color active icon")
        XCTAssertTrue(jobStages.contains(".accessibilitySelectable("), "JobStageRow must preserve .accessibilitySelectable(_:)")

        let board = try String(contentsOf: sourcesDir.appendingPathComponent("PipelineBoardView.swift"), encoding: .utf8)
        XCTAssertTrue(board.contains("AccessibleSelectionChip("), "PipelineBoardView must use AccessibleSelectionChip for filter chips")
        XCTAssertFalse(board.contains("Circle().fill(segmentColor"), "PipelineBoardView legend must use per-kind SF Symbols instead of colored dots")
        XCTAssertTrue(board.contains("Self.segmentSymbol("), "PipelineBoardView legend must use segmentSymbol(_:)")

        let studio = try String(contentsOf: sourcesDir.appendingPathComponent("ResumeStudioViews.swift"), encoding: .utf8)
        XCTAssertTrue(studio.contains("AccessibleStatusBadge(\"Blocking\""), "ResumeStudioViews must render a Blocking AccessibleStatusBadge on blocking cards")
        XCTAssertFalse(studio.contains("Color.red.opacity(0.6)"), "ResumeStudioViews must not use translucent Color.red.opacity(0.6) borders")

        let pipeline = try String(contentsOf: sourcesDir.appendingPathComponent("PipelineView.swift"), encoding: .utf8)
        XCTAssertTrue(pipeline.contains("AccessibleStatusBadge("), "SpendSection must render AccessibleStatusBadge for Near cap / Cap reached")
        XCTAssertTrue(pipeline.contains(".accessibilityValue("), "SpendSection must expose cap warning status via .accessibilityValue")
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

    func testWorkflowStatusAnnouncementsAndNonColorLimitCountersAreEnforced() throws {
        let sourcesDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/VaniApply")

        let coordinator = try String(contentsOf: sourcesDir.appendingPathComponent("FeedbackCoordinator.swift"), encoding: .utf8)
        XCTAssertTrue(coordinator.contains("func announceStatus("), "FeedbackCoordinator must expose announceStatus(_:)")

        let onboarding = try String(contentsOf: sourcesDir.appendingPathComponent("OnboardingWizardSheet.swift"), encoding: .utf8)
        XCTAssertTrue(onboarding.contains("feedback?.announceStatus("), "OnboardingWizardSheet must announce notices and step transitions via FeedbackCoordinator")
        XCTAssertTrue(onboarding.contains("InlineErrorBanner(message: err, announce: false)"), "OnboardingWizardSheet must render pipeline.runError via InlineErrorBanner without double-announcing")
        XCTAssertTrue(onboarding.contains("over limit by"), "OnboardingWizardSheet target summary counter must show non-color error text when over limit")
        XCTAssertTrue(onboarding.contains(".disabled(summaryBusy || overLimit)"), "OnboardingWizardSheet must disable Save when target summary exceeds maxBytes")

        let settings = try String(contentsOf: sourcesDir.appendingPathComponent("SettingsView.swift"), encoding: .utf8)
        XCTAssertTrue(settings.contains("InlineErrorBanner(message: problem, announce: false)"), "SettingsView must render exclusions.problem via InlineErrorBanner without double-announcing")
        XCTAssertTrue(settings.contains("InlineErrorBanner(message: refused)"), "SettingsView ExclusionField must render refused errors via InlineErrorBanner")
        XCTAssertTrue(settings.contains("notesOverLimit"), "SettingsView motivation notes must disable Save and show non-color error text over maxBytes")

        let draft = try String(contentsOf: sourcesDir.appendingPathComponent("DraftSheet.swift"), encoding: .utf8)
        XCTAssertTrue(draft.contains("feedback?.announceStatus("), "DraftSheet must announce async draft completion status")

        let resume = try String(contentsOf: sourcesDir.appendingPathComponent("ResumeViews.swift"), encoding: .utf8)
        XCTAssertTrue(resume.contains("InlineErrorBanner(message: previewError)"), "ResumeViews must render previewError via InlineErrorBanner")

        let retriage = try String(contentsOf: sourcesDir.appendingPathComponent("RetriageViews.swift"), encoding: .utf8)
        XCTAssertTrue(retriage.contains("InlineErrorBanner(") && retriage.contains("announce: false"), "RetriageViews failureView must render via InlineErrorBanner with announce: false")
    }

    func testBorderlessIconButtonGuardrailRejectsUnpaddedBorderlessIconAndAllowsAccessibleIconButton() {
        let badRawIcon = """
        struct Row: View {
            var body: some View {
                Button {
                    refresh()
                } label: {
                    Image(systemName: "arrow.clockwise")
                }
                .buttonStyle(.borderless)
            }
        }
        """
        let badSharedOverride = """
        struct Row: View {
            var body: some View {
                AccessibleIconButton("Refresh", systemImage: "arrow.clockwise", action: refresh)
                    .buttonStyle(.borderless)
            }
        }
        """
        let goodTextBorderless = """
        struct Row: View {
            var body: some View {
                Button("Swap") { swap() }
                    .buttonStyle(.borderless)
            }
        }
        """
        let goodLabelBorderless = """
        struct Row: View {
            var body: some View {
                Button {
                    copy()
                } label: {
                    Label("Copy", systemImage: "doc.on.doc")
                }
                .buttonStyle(.borderless)
            }
        }
        """
        let goodAccessibleIcon = """
        struct Row: View {
            var body: some View {
                AccessibleIconButton("Refresh", systemImage: "arrow.clockwise", action: refresh)
            }
        }
        """
        let goodPaddedBorderless = """
        struct Row: View {
            var body: some View {
                Button {
                    refresh()
                } label: {
                    Image(systemName: "arrow.clockwise")
                        .accessibleHitTarget(minWidth: 28, minHeight: 28)
                }
                .buttonStyle(.borderless)
            }
        }
        """

        XCTAssertEqual(Self.unpaddedBorderlessIconButtonViolations(in: badRawIcon, fileName: "BadRaw.swift").count, 1)
        XCTAssertEqual(Self.unpaddedBorderlessIconButtonViolations(in: badSharedOverride, fileName: "BadOverride.swift").count, 1)
        XCTAssertTrue(Self.unpaddedBorderlessIconButtonViolations(in: goodTextBorderless, fileName: "GoodText.swift").isEmpty)
        XCTAssertTrue(Self.unpaddedBorderlessIconButtonViolations(in: goodLabelBorderless, fileName: "GoodLabel.swift").isEmpty)
        XCTAssertTrue(Self.unpaddedBorderlessIconButtonViolations(in: goodAccessibleIcon, fileName: "GoodIcon.swift").isEmpty)
        XCTAssertTrue(Self.unpaddedBorderlessIconButtonViolations(in: goodPaddedBorderless, fileName: "GoodPadded.swift").isEmpty)
    }

    func testSharedIconControlsAdopt28ptStyleAndCopyAnnouncer() throws {
        let sourcesDir = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .deletingLastPathComponent()
            .appendingPathComponent("Sources/VaniApply")

        let controls = try String(contentsOf: sourcesDir.appendingPathComponent("AccessibilityControls.swift"), encoding: .utf8)
        XCTAssertTrue(controls.contains("struct AccessibleIconButtonStyle: ButtonStyle"), "AccessibilityControls.swift must define AccessibleIconButtonStyle")
        XCTAssertTrue(controls.contains("CGSize(width: 28, height: 28)"), "AccessibleIconButton must default to a 28x28pt hit target")
        XCTAssertTrue(controls.contains(".accessibleHitTarget(minWidth: 28, minHeight: 28)"), "AccessibleCopyButton must enforce a 28x28pt hit target")
        XCTAssertTrue(controls.contains("@Environment(\\.accessibilityAnnouncer)"), "AccessibleCopyButton must announce copy confirmations via accessibilityAnnouncer")
        XCTAssertTrue(controls.contains("HStack(spacing: 4)"), "ReorderControlPair must group move buttons inside a spaced container")
    }

    func testBareProgressViewGuardrailRejectsUnlabeledAndAllowsLabeledHiddenAndDeterminate() {
        let badBare = """
        struct Loading: View {
            var body: some View {
                VStack {
                    ProgressView()
                    ProgressView().controlSize(.small)
                }
            }
        }
        """
        let goodVariants = """
        struct Loading: View {
            var body: some View {
                VStack {
                    AccessibleSpinner("Loading jobs")
                    InlineLoadingStatus("Saving…")
                    ProgressView("Loading jobs…")
                    ProgressView(value: 0.5, total: 1.0)
                    ProgressView()
                        .accessibilityLabel("Loading posting")
                    ProgressView()
                        .controlSize(.small)
                        .padding(.top, 2)
                        .accessibilityHidden(true)
                }
            }
        }
        """

        XCTAssertEqual(Self.bareProgressViewViolations(in: badBare, fileName: "BadLoading.swift").count, 2)
        XCTAssertTrue(Self.bareProgressViewViolations(in: goodVariants, fileName: "GoodLoading.swift").isEmpty)
    }

    func testFixedWidthTextFieldGuardrailRejectsNumericWidthAndAllowsScaledAndFlexibleWidths() {
        let badFields = """
        struct FormRow: View {
            @State private var count = 10
            @State private var budget = 1.0
            var body: some View {
                HStack {
                    TextField("Words", value: $count, format: .number)
                        .labelsHidden()
                        .frame(width: 72)
                    TextField("Budget", value: $budget, format: .number)
                        .frame(width: 100.5, alignment: .trailing)
                }
            }
        }
        """
        let goodFields = """
        struct FormRow: View {
            @ScaledMetric private var customWidth: CGFloat = 88
            @State private var count = 10
            @State private var text = ""
            var body: some View {
                HStack {
                    TextField("Words", value: $count, format: .number)
                        .labelsHidden()
                        .scaledNumericFieldWidth(72)
                    TextField("Limit", value: $count, format: .number)
                        .frame(width: customWidth)
                    TextField("ID", text: $text)
                        .frame(minWidth: 160, maxWidth: 360)
                }
            }
        }
        """

        XCTAssertEqual(Self.fixedWidthTextFieldViolations(in: badFields, fileName: "BadForm.swift").count, 2)
        XCTAssertTrue(Self.fixedWidthTextFieldViolations(in: goodFields, fileName: "GoodForm.swift").isEmpty)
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
        violations.append(contentsOf: unpaddedBorderlessIconButtonViolations(in: stripped, fileName: fileName))
        violations.append(contentsOf: focusableWithoutFocusRingViolations(in: stripped, fileName: fileName))
        violations.append(contentsOf: bareProgressViewViolations(in: stripped, fileName: fileName))
        violations.append(contentsOf: fixedWidthTextFieldViolations(in: stripped, fileName: fileName))
        if analyticsViewFiles.contains(fileName) {
            violations.append(contentsOf: analyticsPlainButtonWithoutHitTargetViolations(in: stripped, fileName: fileName))
        }
        violations.append(contentsOf: semanticContrastViolations(in: stripped, fileName: fileName))
        return violations
    }

    /// Rejects raw uncalibrated `.orange`, `.green`, `.red`, `.teal`, or `.tertiary` text/icon foregrounds
    /// outside the token layer (`VaniChrome.swift`, `AccessibilityControls.swift`).
    private static func semanticContrastViolations(in stripped: String, fileName: String) -> [String] {
        guard fileName != "VaniChrome.swift" && fileName != "AccessibilityControls.swift" else {
            return []
        }
        let patterns: [(pattern: String, message: String)] = [
            (
                #"\.(foregroundStyle|foregroundColor)\s*\([^)]*\.(orange|green|red|teal)\b"#,
                "use SemanticTone or VaniChrome semantic tokens (.healthy, .warning, .problem, .semanticInfo) instead of raw .orange/.green/.red/.teal foregrounds"
            ),
            (
                #"\.(foregroundStyle|foregroundColor)\s*\([^)]*\.tertiary\b"#,
                "avoid .tertiary foregrounds (fails WCAG 2.2 4.5:1 contrast); use .secondary or SemanticTone.neutral"
            ),
            (
                #"\bColor\.(orange|green|red|teal)\b"#,
                "use SemanticTone or VaniChrome semantic tokens (Color.healthy, Color.warning, Color.problem, Color.semanticInfo) instead of raw Color.orange/green/red/teal"
            ),
        ]

        let nsStripped = stripped as NSString
        let fullRange = NSRange(location: 0, length: nsStripped.length)
        var violations: [String] = []
        for entry in patterns {
            guard let regex = try? NSRegularExpression(pattern: entry.pattern) else { continue }
            for match in regex.matches(in: stripped, range: fullRange) {
                let prefix = nsStripped.substring(to: match.range.location)
                let lineNumber = prefix.components(separatedBy: "\n").count
                violations.append("\(fileName):\(lineNumber): \(entry.message)")
            }
        }
        return violations
    }

    /// Rejects raw icon-only `Button` controls styled with `.buttonStyle(.borderless)` that omit
    /// `.accessibleHitTarget(...)` / `AccessibleIconButtonStyle`, and rejects overriding shared
    /// icon controls (`AccessibleIconButton`, `AccessibleDisclosureButton`, `ReorderControlPair`,
    /// `AccessibleCopyButton`) with `.buttonStyle(.borderless)`.
    private static func unpaddedBorderlessIconButtonViolations(in stripped: String, fileName: String) -> [String] {
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let borderlessPattern = #"\.buttonStyle\s*\(\s*(\.borderless|BorderlessButtonStyle\s*\(\s*\))\s*\)"#
        var violations: [String] = []

        func consumeModifierChain(from start: Int) -> Int {
            var cursor = start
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
            return cursor
        }

        func consumeTrailingClosures(from start: Int) -> Int {
            var cursor = start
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
            return cursor
        }

        // 1. Raw icon-only Button with .buttonStyle(.borderless) and no hit target.
        let buttonTarget: [Character] = Array("Button")
        var i = 0
        while i + buttonTarget.count <= chars.count {
            if inString[i]
                || (i > 0 && (isIdentifierContinue(chars[i - 1]) || chars[i - 1] == "."))
                || Array(chars[i..<(i + buttonTarget.count)]) != buttonTarget {
                i += 1
                continue
            }
            let afterKeyword = i + buttonTarget.count
            if afterKeyword < chars.count, isIdentifierContinue(chars[afterKeyword]) {
                i += buttonTarget.count
                continue
            }

            var cursor = skipWhitespaceForward(in: chars, from: afterKeyword)
            if cursor < chars.count, chars[cursor] == "(" {
                guard let closeParen = matchForward(in: chars, openIndex: cursor, open: "(", close: ")", inString: inString) else {
                    i += buttonTarget.count
                    continue
                }
                cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
            }

            let closuresStart = cursor
            let closuresEnd = consumeTrailingClosures(from: closuresStart)
            let chainStart = closuresEnd
            let chainEnd = consumeModifierChain(from: chainStart)

            if closuresEnd > closuresStart, chainEnd > chainStart {
                let bodyText = String(chars[closuresStart..<closuresEnd])
                let chainText = String(chars[chainStart..<chainEnd])
                let hasImage = bodyText.range(of: #"\bImage\s*\(\s*systemName\s*:"#, options: .regularExpression) != nil
                let hasTextOrLabel = bodyText.range(of: #"\b(Label|Text)\s*\("#, options: .regularExpression) != nil
                let isBorderless = chainText.range(of: borderlessPattern, options: .regularExpression) != nil
                let hasHitTarget = bodyText.range(of: #"\.accessibleHitTarget\s*\("#, options: .regularExpression) != nil
                    || chainText.range(of: #"\.accessibleHitTarget\s*\("#, options: .regularExpression) != nil
                    || chainText.range(of: #"AccessibleIconButtonStyle|\.accessibleIcon"#, options: .regularExpression) != nil
                if hasImage, !hasTextOrLabel, isBorderless, !hasHitTarget {
                    let lineNumber = lineNumberAt(index: i, in: chars)
                    violations.append("\(fileName):\(lineNumber): borderless icon Button must use AccessibleIconButton or attach .accessibleHitTarget(minWidth: 28, minHeight: 28)")
                }
            }
            i += buttonTarget.count
        }

        // 2. Shared icon controls should not be stripped back to .buttonStyle(.borderless).
        let sharedControls = [
            "AccessibleIconButton",
            "AccessibleDisclosureButton",
            "ReorderControlPair",
            "AccessibleCopyButton",
        ]
        for controlName in sharedControls {
            let target = Array(controlName)
            var idx = 0
            while idx + target.count <= chars.count {
                if inString[idx]
                    || (idx > 0 && (isIdentifierContinue(chars[idx - 1]) || chars[idx - 1] == "."))
                    || Array(chars[idx..<(idx + target.count)]) != target {
                    idx += 1
                    continue
                }
                let afterKeyword = idx + target.count
                if afterKeyword < chars.count, isIdentifierContinue(chars[afterKeyword]) {
                    idx += target.count
                    continue
                }
                var cursor = skipWhitespaceForward(in: chars, from: afterKeyword)
                guard cursor < chars.count, chars[cursor] == "(" else {
                    idx += target.count
                    continue
                }
                guard let closeParen = matchForward(in: chars, openIndex: cursor, open: "(", close: ")", inString: inString) else {
                    idx += target.count
                    continue
                }
                cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
                cursor = consumeTrailingClosures(from: cursor)
                let chainStart = cursor
                let chainEnd = consumeModifierChain(from: chainStart)
                if chainEnd > chainStart {
                    let chainText = String(chars[chainStart..<chainEnd])
                    if chainText.range(of: borderlessPattern, options: .regularExpression) != nil {
                        let lineNumber = lineNumberAt(index: idx, in: chars)
                        violations.append("\(fileName):\(lineNumber): do not override \(controlName) with .buttonStyle(.borderless); it already applies AccessibleIconButtonStyle (28x28pt)")
                    }
                }
                idx += target.count
            }
        }

        return violations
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

    /// Rejects bare `ProgressView()` calls lacking `.accessibilityLabel(...)` or `.accessibilityHidden(true)`.
    /// Labeled (`ProgressView("…")`) and determinate (`ProgressView(value:...)`) variants are allowed.
    private static func bareProgressViewViolations(in stripped: String, fileName: String) -> [String] {
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let target: [Character] = Array("ProgressView")
        var violations: [String] = []
        var i = 0

        while i + target.count <= chars.count {
            if inString[i]
                || (i > 0 && (isIdentifierContinue(chars[i - 1]) || chars[i - 1] == "."))
                || Array(chars[i..<(i + target.count)]) != target {
                i += 1
                continue
            }
            let afterName = i + target.count
            if afterName < chars.count, isIdentifierContinue(chars[afterName]) {
                i += target.count
                continue
            }

            let openParen = skipWhitespaceForward(in: chars, from: afterName)
            guard openParen < chars.count, chars[openParen] == "(",
                  let closeParen = matchForward(in: chars, openIndex: openParen, open: "(", close: ")", inString: inString) else {
                i += target.count
                continue
            }

            let args = String(chars[(openParen + 1)..<closeParen]).trimmingCharacters(in: .whitespacesAndNewlines)
            if !args.isEmpty {
                i = closeParen + 1
                continue
            }

            var cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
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

            let chain = cursor > chainStart ? String(chars[chainStart..<cursor]) : ""
            let hasLabel = chain.range(of: #"\.accessibilityLabel\s*\("#, options: .regularExpression) != nil
            let isHidden = chain.range(of: #"\.accessibilityHidden\s*\(\s*true\s*\)"#, options: .regularExpression) != nil
            if !hasLabel && !isHidden {
                let lineNumber = lineNumberAt(index: i, in: chars)
                violations.append("\(fileName):\(lineNumber): bare ProgressView() must use AccessibleSpinner(...), InlineLoadingStatus(...), or attach .accessibilityLabel(...) / .accessibilityHidden(true)")
            }

            i = closeParen + 1
        }
        return violations
    }

    /// Rejects `TextField(...)` modifier chains that apply an unscaled numeric `.frame(width: ...)`.
    private static func fixedWidthTextFieldViolations(in stripped: String, fileName: String) -> [String] {
        let chars = Array(stripped)
        let inString = stringLiteralMask(for: chars)
        let target: [Character] = Array("TextField")
        var violations: [String] = []
        var i = 0

        while i + target.count <= chars.count {
            if inString[i]
                || (i > 0 && (isIdentifierContinue(chars[i - 1]) || chars[i - 1] == "."))
                || Array(chars[i..<(i + target.count)]) != target {
                i += 1
                continue
            }
            let afterName = i + target.count
            if afterName < chars.count, isIdentifierContinue(chars[afterName]) {
                i += target.count
                continue
            }

            let openParen = skipWhitespaceForward(in: chars, from: afterName)
            guard openParen < chars.count, chars[openParen] == "(",
                  let closeParen = matchForward(in: chars, openIndex: openParen, open: "(", close: ")", inString: inString) else {
                i += target.count
                continue
            }

            var cursor = skipWhitespaceForward(in: chars, from: closeParen + 1)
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
                if chain.range(of: #"\.frame\s*\([^)]*\bwidth\s*:\s*[0-9]+(?:\.[0-9]+)?\b"#, options: .regularExpression) != nil {
                    let lineNumber = lineNumberAt(index: i, in: chars)
                    violations.append("\(fileName):\(lineNumber): TextField must not use an unscaled numeric .frame(width:); use .scaledNumericFieldWidth(_:) or @ScaledMetric")
                }
            }

            i = closeParen + 1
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
