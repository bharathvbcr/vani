import AppKit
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

    // MARK: - AdaptiveFormRow & ScaledPopoverContainer

    func testAdaptiveFormRowSwitchesToVerticalStackAtAccessibilitySizes() {
        XCTAssertFalse(AdaptiveFormRow<Text, Text>.usesVerticalStack(for: .small))
        XCTAssertFalse(AdaptiveFormRow<Text, Text>.usesVerticalStack(for: .large))
        XCTAssertFalse(AdaptiveFormRow<Text, Text>.usesVerticalStack(for: .xxxLarge))
        XCTAssertTrue(AdaptiveFormRow<Text, Text>.usesVerticalStack(for: .accessibility1))
        XCTAssertTrue(AdaptiveFormRow<Text, Text>.usesVerticalStack(for: .accessibility3))
        XCTAssertTrue(AdaptiveFormRow<Text, Text>.usesVerticalStack(for: .accessibility5))
    }

    func testScaledPopoverContainerClampsDimensionsWithinVisibleScreenBounds() {
        let laptopFrame = CGRect(x: 0, y: 0, width: 1280, height: 800)

        let normal = ScaledPopoverContainer<EmptyView>.clampedDimensions(
            scaledWidth: 340,
            scaledMaxHeight: 640,
            visibleFrame: laptopFrame
        )
        XCTAssertEqual(normal.width, 340)
        XCTAssertEqual(normal.maxHeight, 640)

        // Accessibility scale-up stays bounded inside visible screen frame.
        let oversized = ScaledPopoverContainer<EmptyView>.clampedDimensions(
            scaledWidth: 1600,
            scaledMaxHeight: 1400,
            visibleFrame: laptopFrame
        )
        XCTAssertEqual(oversized.width, 1280 - 48)
        XCTAssertEqual(oversized.maxHeight, 800 - 64)

        // Adversarial / non-finite / negative values clamp safely to positive minimums.
        let adversarial = ScaledPopoverContainer<EmptyView>.clampedDimensions(
            scaledWidth: -20,
            scaledMaxHeight: .nan,
            visibleFrame: .zero
        )
        XCTAssertGreaterThanOrEqual(adversarial.width, 160)
        XCTAssertGreaterThanOrEqual(adversarial.maxHeight ?? 0, 180)
    }

    // MARK: - LiveStatusAnnouncementGate

    @MainActor
    func testLiveStatusAnnouncementGateDeduplicatesThrottlesAndAnnouncesCompletions() {
        var now: TimeInterval = 10.0
        var announced: [String] = []
        let announcer = AccessibilityAnnouncer { message, _ in
            announced.append(message)
        }
        let gate = LiveStatusAnnouncementGate(
            announcer: announcer,
            minimumInterval: 0.75,
            now: { now }
        )

        // Empty or whitespace messages are ignored.
        XCTAssertFalse(gate.post(nil))
        XCTAssertFalse(gate.post("   \n  "))
        XCTAssertEqual(announced, [])

        // Initial start announcement passes.
        XCTAssertTrue(gate.post("Drafting answer…"))
        XCTAssertEqual(announced, ["Drafting answer…"])

        // Identical duplicate is suppressed even after the throttle interval.
        now += 5.0
        XCTAssertFalse(gate.post("Drafting answer…"))
        XCTAssertEqual(announced, ["Drafting answer…"])

        // Rapid non-completion tick within minimumInterval is throttled.
        now += 0.2
        XCTAssertFalse(gate.post("Still drafting…"))
        XCTAssertEqual(announced, ["Drafting answer…"])

        // Distinct completion transition announces immediately even within minimumInterval.
        XCTAssertTrue(gate.post("Drafted with Claude.", isCompletion: true))
        XCTAssertEqual(announced, ["Drafting answer…", "Drafted with Claude."])

        // After reset, the same message can announce again in a new cycle.
        gate.reset()
        XCTAssertTrue(gate.post("Drafting answer…"))
        XCTAssertEqual(announced, ["Drafting answer…", "Drafted with Claude.", "Drafting answer…"])
    }

    // MARK: - ImageRenderer Dynamic Type verification

    @MainActor
    private func renderDynamicType<V: View>(
        _ name: String,
        view: V,
        size: DynamicTypeSize,
        width: CGFloat? = nil,
        height: CGFloat? = nil
    ) throws -> CGSize {
        let sized = view
            .environment(\.dynamicTypeSize, size)
            .frame(width: width, height: height)
            .background(Color(nsColor: .windowBackgroundColor))
        let renderer = ImageRenderer(content: sized)
        renderer.scale = 1
        let image = try XCTUnwrap(renderer.nsImage, "\(name) at \(size) should produce an image")
        XCTAssertTrue(image.size.width.isFinite && image.size.width > 0, "\(name) at \(size) must have positive width")
        XCTAssertTrue(image.size.height.isFinite && image.size.height > 0, "\(name) at \(size) must have positive height")
        if let width {
            XCTAssertLessThanOrEqual(image.size.width, width + 1, "\(name) at \(size) should not clip beyond \(width)pt")
        }
        return image.size
    }

    @MainActor
    func testAdaptiveFormRowReflowsTallerAtAccessibilitySize() throws {
        let row = AdaptiveFormRow(labelWidth: 196) {
            Text("Semantic, before advance")
                .foregroundStyle(.secondary)
        } content: {
            Text("42 postings evaluated cleanly")
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .padding(8)

        let defaultSize = try renderDynamicType("AdaptiveFormRow-default", view: row, size: .large, width: 420)
        let ax3Size = try renderDynamicType("AdaptiveFormRow-ax3", view: row, size: .accessibility3, width: 420)
        XCTAssertGreaterThan(
            ax3Size.height,
            defaultSize.height,
            "AdaptiveFormRow should stack vertically and grow taller at AX3 than at default size"
        )
    }

    @MainActor
    func testKeyPopoversAndFormsRenderCleanlyAtDefaultAndAX3() throws {
        let tempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("vani-dynamic-type-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: tempDir, withIntermediateDirectories: true)
        addTeardownBlock { try? FileManager.default.removeItem(at: tempDir) }

        let fakeVani = tempDir.appendingPathComponent("vani")
        let store = BankStore(directory: tempDir)
        let appModel = AppModel(store: store, autoRegisterAgent: false, autoStartTimer: false)
        let jobs = JobsModel(client: { JobsClient(vaniBinary: fakeVani, timeout: 1) })
        let pipeline = PipelineModel(client: { PipelineClient(vaniBinary: fakeVani, timeout: 1) })
        let doctor = DoctorModel(client: nil)
        let exclusions = ExclusionsEditor(client: { ExclusionsClient(vaniBinary: fakeVani) })
        let studioEditor = ResumeStudioEditor(key: "fx:1", resume: jobs.resume, job: nil)

        let doctorPlanJSON = """
        {"model":"claude-opus-5-5","runs_read":30,"boards_signaled":7,"drops_sampled":40,"seed":"2026-W46",\
        "worst_case_usd":1.22,"requests":{"boards":"b","drops":"d"},"sent":false}
        """
        let doctorPlan = try JSONDecoder().decode(DoctorReply.self, from: Data(doctorPlanJSON.utf8))

        for size in [DynamicTypeSize.large, DynamicTypeSize.accessibility3] {
            _ = try renderDynamicType(
                "PipelineView",
                view: PipelineView()
                    .environment(pipeline)
                    .environment(appModel)
                    .environment(doctor),
                size: size,
                width: 720,
                height: 640
            )

            _ = try renderDynamicType(
                "LocationFilterPopover",
                view: LocationFilterPopover(search: .constant(""))
                    .environment(jobs),
                size: size
            )

            _ = try renderDynamicType(
                "SwapPopover",
                view: SwapPopover(editor: studioEditor, place: .summary, close: {}),
                size: size
            )

            _ = try renderDynamicType(
                "DraftSheet",
                view: DraftSheet(company: "Acme", title: "Staff Engineer")
                    .environment(appModel),
                size: size,
                width: 620,
                height: 540
            )

            _ = try renderDynamicType(
                "SettingsView",
                view: SettingsView()
                    .environment(appModel)
                    .environment(jobs)
                    .environment(exclusions),
                size: size,
                width: 680,
                height: 640
            )

            _ = try renderDynamicType(
                "DoctorConfirmSheet",
                view: DoctorConfirmSheet(plan: doctorPlan)
                    .environment(doctor),
                size: size,
                width: 560,
                height: 480
            )

            _ = try renderDynamicType(
                "DoctorSection",
                view: DoctorSection()
                    .environment(doctor),
                size: size,
                width: 560
            )
        }
    }
}
