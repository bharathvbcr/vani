import SwiftUI
import XCTest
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
}
