import AppKit
import SwiftUI
import XCTest
@testable import VaniApply
import VaniApplyKit

/// Unit and ImageRenderer verification for the shared non-color status primitives
/// (`AccessibleSelectionChip`, `AccessibleStatusBadge`, `AccessibleStatusTone`) and their
/// adoption across `JobStageRow`, `PipelineBoardView`, and `SpendSection`.
@MainActor
final class AccessibleStatusPrimitivesTests: XCTestCase {
    private func decodeBackend(_ json: String) throws -> PipelineStatus.Backend {
        try JSONDecoder().decode(PipelineStatus.Backend.self, from: Data(json.utf8))
    }

    private func decodeBackends(_ json: String) throws -> PipelineStatus.Backends {
        try JSONDecoder().decode(PipelineStatus.Backends.self, from: Data(json.utf8))
    }

    private func renderView<V: View>(
        _ name: String,
        width: CGFloat,
        colorScheme: ColorScheme = .light,
        dynamicTypeSize: DynamicTypeSize = .medium,
        _ view: V
    ) throws -> NSImage {
        let renderer = ImageRenderer(
            content: view
                .frame(width: width)
                .background(Color(nsColor: .windowBackgroundColor))
                .environment(\.colorScheme, colorScheme)
                .environment(\.dynamicTypeSize, dynamicTypeSize)
        )
        renderer.scale = 1
        let image = try XCTUnwrap(renderer.nsImage, name)
        XCTAssertGreaterThan(image.size.width, 0, name)
        XCTAssertLessThanOrEqual(image.size.width, width + 1, "\(name) should fit within \(width)pt")
        XCTAssertGreaterThan(image.size.height, 0, name)
        return image
    }

    // MARK: SpendCapStatus

    func testSpendCapStatusThresholdsAndAccessibilityValues() throws {
        let underCap = try decodeBackend(#"{"ok":true,"name":"OpenAI","kind":"llm","cap_usd":5.0,"spent_usd":3.99,"remaining_usd":1.01,"exhausted":false}"#)
        XCTAssertEqual(SpendCapStatus.status(for: underCap), .normal)
        XCTAssertNil(SpendCapStatus.status(for: underCap).badgeTitle)
        let underValue = SpendCapStatus.accessibilityValue(for: underCap, fraction: 0.798, amountText: "$3.99 of $5.00 ($1.01 left)")
        XCTAssertFalse(underValue.contains("Near cap"))
        XCTAssertFalse(underValue.contains("Cap reached"))

        let atEighty = try decodeBackend(#"{"ok":true,"name":"OpenAI","kind":"llm","cap_usd":5.0,"spent_usd":4.0,"remaining_usd":1.0,"exhausted":false}"#)
        XCTAssertEqual(SpendCapStatus.status(for: atEighty), .nearCap)
        XCTAssertEqual(SpendCapStatus.status(for: atEighty).badgeTitle, "Near cap")
        XCTAssertEqual(SpendCapStatus.status(for: atEighty).badgeTone, .warning)
        XCTAssertNotNil(SpendCapStatus.status(for: atEighty).badgeSymbol)
        let eightyValue = SpendCapStatus.accessibilityValue(for: atEighty, fraction: 0.8, amountText: "$4.00 of $5.00 ($1.00 left)")
        XCTAssertTrue(eightyValue.hasPrefix("Near cap, 80%"), "got \(eightyValue)")

        let atNinetyNine = try decodeBackend(#"{"ok":true,"name":"OpenAI","kind":"llm","cap_usd":5.0,"spent_usd":4.95,"remaining_usd":0.05,"exhausted":false}"#)
        XCTAssertEqual(SpendCapStatus.status(for: atNinetyNine), .nearCap)

        let atFull = try decodeBackend(#"{"ok":true,"name":"OpenAI","kind":"llm","cap_usd":5.0,"spent_usd":5.0,"remaining_usd":0.0,"exhausted":true}"#)
        XCTAssertEqual(SpendCapStatus.status(for: atFull), .capReached)
        XCTAssertEqual(SpendCapStatus.status(for: atFull).badgeTitle, "Cap reached")
        XCTAssertEqual(SpendCapStatus.status(for: atFull).badgeTone, .error)
        let fullValue = SpendCapStatus.accessibilityValue(for: atFull, fraction: 1.0, amountText: "$5.00 of $5.00: spent")
        XCTAssertTrue(fullValue.hasPrefix("Cap reached, 100%"), "got \(fullValue)")

        let unknown = try decodeBackend(#"{"ok":false,"reason":"unreadable","name":"OpenAI","kind":"llm","cap_usd":5.0}"#)
        XCTAssertEqual(SpendCapStatus.status(for: unknown), .normal)
    }

    // MARK: PipelineBoardView segment symbols & divider

    func testPipelineBoardSegmentKindsMapToDistinctSymbols() {
        let kinds: [PipelineBoard.Segment.Kind] = [.scraped, .broken, .limited, .skipped, .left]
        let symbols = kinds.map(PipelineBoardView.segmentSymbol)
        XCTAssertEqual(Set(symbols).count, kinds.count, "every segment kind must use a distinct SF Symbol: \(symbols)")
        for symbol in symbols {
            XCTAssertFalse(symbol.isEmpty)
        }
        XCTAssertEqual(PipelineBoardView.segmentDividerWidth, 2)
    }

    // MARK: JobStageViews non-color active indicator

    func testJobStageActiveIndicatorCoversEveryStageIncludingWithdrawn() {
        XCTAssertFalse(JobStageViews.activeSymbol.isEmpty)
        for stage in JobStage.allCases {
            for scheme in [ColorScheme.light, ColorScheme.dark] {
                for contrast in [ColorSchemeContrast.standard, ColorSchemeContrast.increased] {
                    let border = JobStageViews.activeBorderColor(stage, colorScheme: scheme, contrast: contrast)
                    XCTAssertNotEqual(border, Color.clear, "\(stage) must have a visible active border")
                }
            }
        }
        XCTAssertEqual(
            JobStageViews.activeBorderColor(.withdrawn, colorScheme: .light, contrast: .standard),
            Color.primary,
            ".withdrawn active border must use .primary rather than low-contrast gray"
        )
    }

    // MARK: ImageRenderer smoke across Light, Dark, and Accessibility Dynamic Type

    func testSharedStatusPrimitivesRenderAcrossAppearancesAndDynamicType() throws {
        let chipsAndBadges = VStack(alignment: .leading, spacing: 8) {
            HStack(spacing: 8) {
                AccessibleSelectionChip("All", isSelected: false) {}
                AccessibleSelectionChip("Problems", isSelected: true) {}
            }
            HStack(spacing: 8) {
                AccessibleStatusBadge("Blocking", tone: .error)
                AccessibleStatusBadge("Near cap", tone: .warning)
                AccessibleStatusBadge("Cap reached", tone: .error, systemImage: "exclamationmark.octagon.fill")
                AccessibleStatusBadge("Healthy", tone: .success)
            }
        }
        .padding(12)

        for scheme in [ColorScheme.light, ColorScheme.dark] {
            _ = try renderView("primitives-\(scheme)", width: 480, colorScheme: scheme, chipsAndBadges)
        }
        _ = try renderView("primitives-a11y3", width: 320, colorScheme: .light, dynamicTypeSize: .accessibility3, chipsAndBadges)
    }

    func testJobStageRowPipelineBoardAndSpendSectionRenderCleanly() throws {
        var job = Job(key: "fx:alpha:1", company: "Acme", title: "Staff Engineer")
        job.stage = .withdrawn
        let jobsModel = JobsModel {
            JobsClient(vaniBinary: URL(fileURLWithPath: "/usr/bin/true"), timeout: 5)
        }

        let stageRow = JobStageRow(job: job)
            .environment(jobsModel)
            .padding(12)
        for scheme in [ColorScheme.light, ColorScheme.dark] {
            _ = try renderView("stage-row-\(scheme)", width: 420, colorScheme: scheme, stageRow)
        }

        let lastRun = PipelineStatus.LastRun(
            state: .ok,
            boards: PipelineStatus.LastRun.Boards(
                configured: 60,
                read: 42,
                failed: 3,
                rateLimited: 2,
                skipped: 5,
                notReached: 8,
                listed: 120,
                items: [
                    PipelineStatus.LastRun.Boards.Item(
                        ats: "greenhouse",
                        token: "acme",
                        company: "Acme",
                        outcome: .failed,
                        error: "HTTP 500"
                    ),
                ]
            )
        )
        let board = try XCTUnwrap(PipelineBoard.present(lastRun))
        let defaults = try XCTUnwrap(UserDefaults(suiteName: "a11y-status-tests-\(UUID().uuidString)"))
        let pipelineModel = PipelineModel(
            client: { PipelineClient(vaniBinary: URL(fileURLWithPath: "/usr/bin/true"), timeout: 5) },
            defaults: defaults
        )

        for compact in [false, true] {
            for scheme in [ColorScheme.light, ColorScheme.dark] {
                _ = try renderView(
                    "board-compact-\(compact)-\(scheme)",
                    width: compact ? 360 : 640,
                    colorScheme: scheme,
                    PipelineBoardView(board: board, compact: compact).environment(pipelineModel)
                )
            }
        }

        let backends = try decodeBackends(#"""
        {
          "ok": true,
          "day": "2026-12-16",
          "items": [
            {"ok":true,"name":"OpenAI","kind":"llm","cap_usd":5.0,"spent_usd":4.25,"remaining_usd":0.75,"exhausted":false},
            {"ok":true,"name":"OpenRouter","kind":"openrouter","cap_usd":2.0,"spent_usd":2.0,"remaining_usd":0.0,"exhausted":true}
          ]
        }
        """#)
        for scheme in [ColorScheme.light, ColorScheme.dark] {
            _ = try renderView("spend-\(scheme)", width: 520, colorScheme: scheme, SpendSection(backends: backends))
        }
        _ = try renderView("spend-a11y3", width: 360, colorScheme: .light, dynamicTypeSize: .accessibility3, SpendSection(backends: backends))
    }
}
