import SwiftUI
import XCTest
import VaniApplyKit
@testable import VaniApply

final class ResponsiveLayoutTests: XCTestCase {
    func testFourColumnGridStepsDownCleanlyWithoutThreeColumnOrphan() {
        // 820pt minimum window with ~180pt sidebar and 40pt paneColumn insets -> ~600pt width.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 600,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            4
        )
        // Width that fits 3 tiles but not 4 steps down to 2 (2x2) to avoid an orphan row.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 520,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            2
        )
        // Narrower width still fits 2 columns.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 300,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            2
        )
        // Very narrow width steps down to 1 column.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 220,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            1
        )
    }

    func testAccessibilityTextSizeCapsGridAtTwoColumnsAndStepsDownToOne() {
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 960,
                minItemWidth: 180,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: true
            ),
            2
        )
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 340,
                minItemWidth: 200,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: true
            ),
            1
        )
    }

    func testExpandedInsightsGridColumnBreakpoints() {
        // 820pt window (~616pt content) -> 1 wide column.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 616,
                minItemWidth: 320,
                maxColumns: 3,
                spacing: 12,
                isAccessibilitySize: false
            ),
            1
        )
        // 1180pt default window (~976pt content) -> 2 columns.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 976,
                minItemWidth: 320,
                maxColumns: 3,
                spacing: 12,
                isAccessibilitySize: false
            ),
            2
        )
        // Wide external monitor (~1240pt content) -> 3 columns.
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 1240,
                minItemWidth: 320,
                maxColumns: 3,
                spacing: 12,
                isAccessibilitySize: false
            ),
            3
        )
    }

    func testAdversarialDimensionsNeverCrashOrReturnZero() {
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 0,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            1
        )
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: -50,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            1
        )
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: .infinity,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: false
            ),
            4
        )
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: .infinity,
                minItemWidth: 140,
                maxColumns: 4,
                spacing: 12,
                isAccessibilitySize: true
            ),
            2
        )
        XCTAssertEqual(
            AdaptiveGridLayout.columnCount(
                for: 500,
                minItemWidth: 0,
                maxColumns: 0,
                spacing: -10,
                isAccessibilitySize: false
            ),
            1
        )
    }

    func testMetricValueStylesMapToSemanticTextStyles() {
        XCTAssertEqual(MetricValueStyle.hero.textStyle, .largeTitle)
        XCTAssertEqual(MetricValueStyle.prominent.textStyle, .title)
        XCTAssertEqual(MetricValueStyle.compact.textStyle, .title3)
        XCTAssertEqual(MetricValueStyle.inline.textStyle, .callout)
    }

    func testInsightsLayoutModeOrderAndTitles() {
        XCTAssertEqual(InsightsLayoutMode.allCases, [.strip, .grid])
        XCTAssertEqual(InsightsLayoutMode.strip.title, "Strip")
        XCTAssertEqual(InsightsLayoutMode.grid.title, "Grid")
    }

    func testScatterPresentationModeOrderAndTitles() {
        XCTAssertEqual(ScatterPresentationMode.allCases, [.chart, .table])
        XCTAssertEqual(ScatterPresentationMode.chart.title, "Chart")
        XCTAssertEqual(ScatterPresentationMode.table.title, "Table")
    }

    func testAnalyticsGridAutoPromotesAtAccessibilityTextSizes() {
        XCTAssertFalse(AdaptiveGridLayout.usesGridLayout(requestedGrid: false, dynamicTypeSize: .large))
        XCTAssertFalse(AdaptiveGridLayout.usesGridLayout(requestedGrid: false, dynamicTypeSize: .xxxLarge))
        XCTAssertTrue(AdaptiveGridLayout.usesGridLayout(requestedGrid: true, dynamicTypeSize: .large))
        XCTAssertTrue(AdaptiveGridLayout.usesGridLayout(requestedGrid: false, dynamicTypeSize: .accessibility1))
        XCTAssertTrue(AdaptiveGridLayout.usesGridLayout(requestedGrid: false, dynamicTypeSize: .accessibility5))
    }

    func testBarRowAccessibilityLabelIncludesStructuredDetails() {
        let simple = BarRow(
            id: "strong_fit",
            label: "Strong fit",
            segments: [(5, .green)]
        )
        XCTAssertEqual(simple.accessibilityLabel, "Strong fit: 5")

        let targetKeyword = BarRow(
            id: "swift",
            label: "Swift",
            segments: [(12, .green)],
            badge: "Target",
            accessibilityDetail: "in target summary"
        )
        XCTAssertEqual(targetKeyword.accessibilityLabel, "Swift: 12, in target summary")

        let company = BarRow(
            id: "acme",
            label: "Acme",
            segments: [(3, .green), (7, .gray)],
            detailText: "3 strong",
            accessibilityDetail: "3 strong fits"
        )
        XCTAssertEqual(company.total, 10)
        XCTAssertEqual(company.accessibilityLabel, "Acme: 10, 3 strong fits")
    }

    func testRelevanceScatterPointAccessibilityLabelIncludesFitAndDateSource() throws {
        let postedJSON = """
        {"key":"fx:1","company":"Alpha Labs","title":"Platform Engineer","status":"kept","triage":{"role_fit":"strong_fit"},"relevance":85,"age_days":9,"fresh_src":"posted"}
        """
        let seenJSON = """
        {"key":"fx:2","company":"Beta Systems","title":"Data Engineer","status":"kept","triage":{"role_fit":"partial_fit"},"relevance":42,"age_days":0,"fresh_src":"seen"}
        """
        let decoder = JSONDecoder()
        let postedJob = try decoder.decode(Job.self, from: Data(postedJSON.utf8))
        let seenJob = try decoder.decode(Job.self, from: Data(seenJSON.utf8))

        let postedLabel = RelevanceScatter.pointAccessibilityLabel(postedJob)
        XCTAssertTrue(postedLabel.hasPrefix("Platform Engineer, Alpha Labs, fit "), postedLabel)
        XCTAssertTrue(postedLabel.contains("relevance 85"), postedLabel)
        XCTAssertTrue(postedLabel.contains("9 days old"), postedLabel)
        XCTAssertTrue(postedLabel.contains("dated by board"), postedLabel)

        let seenLabel = RelevanceScatter.pointAccessibilityLabel(seenJob)
        XCTAssertTrue(seenLabel.hasPrefix("Data Engineer, Beta Systems, fit "), seenLabel)
        XCTAssertTrue(seenLabel.contains("relevance 42"), seenLabel)
        XCTAssertTrue(seenLabel.contains("today"), seenLabel)
        XCTAssertTrue(seenLabel.contains("dated by first sight"), seenLabel)
    }

    @MainActor
    func testAccessibleSpinnerAndInlineLoadingStatusValidateNonEmptyLabels() {
        XCTAssertNil(AccessibleSpinner.validatedLabel(""))
        XCTAssertNil(AccessibleSpinner.validatedLabel("   \n\t  "))
        XCTAssertEqual(AccessibleSpinner.validatedLabel("  Loading jobs  "), "Loading jobs")

        let smallSpinner = AccessibleSpinner("Loading saved searches")
        XCTAssertEqual(smallSpinner.label, "Loading saved searches")
        XCTAssertEqual(smallSpinner.controlSize, .small)

        let regularSpinner = AccessibleSpinner("Loading audit", controlSize: nil)
        XCTAssertEqual(regularSpinner.label, "Loading audit")
        XCTAssertNil(regularSpinner.controlSize)

        let inlineStatus = InlineLoadingStatus("Saving…", font: .caption)
        XCTAssertEqual(inlineStatus.content.message, "Saving…")
        XCTAssertTrue(inlineStatus.content.secondary)
    }

    func testAccessibleLabeledFieldFallsBackToVerticalAtAccessibilitySizes() {
        XCTAssertFalse(
            AccessibleLabeledField<EmptyView>.usesVerticalFallback(
                for: .horizontal(labelWidth: 90),
                dynamicTypeSize: .large
            )
        )
        XCTAssertFalse(
            AccessibleLabeledField<EmptyView>.usesVerticalFallback(
                for: .horizontal(labelWidth: 90),
                dynamicTypeSize: .xxxLarge
            )
        )
        XCTAssertTrue(
            AccessibleLabeledField<EmptyView>.usesVerticalFallback(
                for: .horizontal(labelWidth: 90),
                dynamicTypeSize: .accessibility1
            )
        )
        XCTAssertTrue(
            AccessibleLabeledField<EmptyView>.usesVerticalFallback(
                for: .horizontal(labelWidth: 90),
                dynamicTypeSize: .accessibility5
            )
        )
        XCTAssertTrue(
            AccessibleLabeledField<EmptyView>.usesVerticalFallback(
                for: .vertical,
                dynamicTypeSize: .large
            )
        )
    }

    func testAccessibleIconControlDefaultHitTargetIs28pt() {
        XCTAssertEqual(AccessibleIconButton.defaultHitTarget, CGSize(width: 28, height: 28))
        let style = AccessibleIconButtonStyle()
        XCTAssertEqual(style.minWidth, 28)
        XCTAssertEqual(style.minHeight, 28)
        XCTAssertEqual(style.cornerRadius, 6)
    }

    @MainActor
    func testAccessibleCopyButtonAnnouncesCopyConfirmation() {
        var announced: [String] = []
        var copiedStrings: [String] = []
        let announcer = AccessibilityAnnouncer { message, _ in
            announced.append(message)
        }

        let jobTitleAnnouncement = AccessibleCopyButton.defaultAnnouncement(for: "Copy job title")
        XCTAssertEqual(jobTitleAnnouncement, "Copied job title")
        AccessibleCopyButton.performCopy(
            text: "Staff Platform Engineer",
            announcement: jobTitleAnnouncement,
            announcer: announcer,
            writeToPasteboard: { copiedStrings.append($0) }
        )

        let errorAnnouncement = AccessibleCopyButton.defaultAnnouncement(for: "Copy error details")
        XCTAssertEqual(errorAnnouncement, "Copied error details")
        AccessibleCopyButton.performCopy(
            text: "Sync failed\nConnection reset",
            announcement: errorAnnouncement,
            announcer: announcer,
            writeToPasteboard: { copiedStrings.append($0) }
        )

        XCTAssertEqual(copiedStrings, ["Staff Platform Engineer", "Sync failed\nConnection reset"])
        XCTAssertEqual(announced, ["Copied job title", "Copied error details"])
        XCTAssertEqual(AccessibleCopyButton.defaultAnnouncement(for: "Copy"), "Copied to clipboard")
    }

    @MainActor
    func testNarrowResumeStudioActionBarFitsWithinMinimumSplitPaneWidth() throws {
        // Minimum supported Resume Studio split-pane width is 380pt (332pt inside padded entry card).
        let narrowWidth: CGFloat = 380
        let sampleHeader = VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .center, spacing: 8) {
                VStack(alignment: .leading, spacing: 1) {
                    Text(verbatim: "Principal Distributed Systems & Infrastructure Reliability Engineer")
                        .font(.subheadline.weight(.semibold))
                        .lineLimit(1)
                        .truncationMode(.tail)
                    Text(verbatim: "Very Long Organization Name International · 2021 – Present")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .frame(minWidth: 0, maxWidth: .infinity, alignment: .leading)
                HStack(spacing: 6) {
                    Button("Swap") {}
                        .buttonStyle(.borderless)
                    AccessibleDisclosureButton(
                        "Override entry fields",
                        systemImage: "slider.horizontal.3",
                        isExpanded: false
                    ) {}
                    ReorderControlPair(
                        itemName: "entry",
                        canMoveUp: true,
                        canMoveDown: true,
                        onMoveUp: {},
                        onMoveDown: {}
                    )
                    AccessibleIconButton("Remove entry", systemImage: "xmark.circle") {}
                }
                .fixedSize(horizontal: true, vertical: false)
            }
            HStack(alignment: .center, spacing: 6) {
                Text(verbatim: "Principal Distributed Systems Engineer")
                    .font(.title2.bold())
                    .lineLimit(1)
                    .truncationMode(.tail)
                AccessibleCopyButton("Copy job title", text: "Principal Distributed Systems Engineer")
            }
        }
        .padding(10)
        .frame(width: narrowWidth)

        let renderer = ImageRenderer(content: sampleHeader)
        renderer.scale = 1
        let image = try XCTUnwrap(renderer.nsImage, "narrow action bar should render at 380pt")
        XCTAssertGreaterThan(image.size.width, 0)
        XCTAssertLessThanOrEqual(
            image.size.width,
            narrowWidth + 1,
            "spaced 28pt action bar must not overflow 380pt minimum split-pane width"
        )
        XCTAssertGreaterThanOrEqual(image.size.height, 28)
    }
}
