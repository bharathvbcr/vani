import SwiftUI

extension ShapeStyle where Self == Color {
    /// Semantic color tokens for status indicators and job marks across Vani Apply.
    static var warning: Color { .orange }
    static var saved: Color { .orange }
    static var applied: Color { .green }
    static var problem: Color { .red }
    static var healthy: Color { .green }
}

extension View {
    /// Shared bordered card chrome: secondary background fill with a hairline separator border.
    func cardStyle(padding: CGFloat = 14, cornerRadius: CGFloat = 12) -> some View {
        self.padding(padding)
            .background(.background.secondary, in: RoundedRectangle(cornerRadius: cornerRadius))
            .overlay(RoundedRectangle(cornerRadius: cornerRadius).strokeBorder(.separator))
    }

    /// The content column of a pane (Home, Pipeline, Audit). One inset for all of
    /// them, held to the leading edge like the grouped forms, so the content does
    /// not move or resize horizontally when switching between panes.
    func paneColumn(maxWidth: CGFloat = 1000, fillHeight: Bool = false) -> some View {
        padding(20)
            .frame(
                maxWidth: maxWidth,
                maxHeight: fillHeight ? .infinity : nil,
                alignment: fillHeight ? .topLeading : .leading
            )
            .frame(
                maxWidth: .infinity,
                maxHeight: fillHeight ? .infinity : nil,
                alignment: fillHeight ? .topLeading : .leading
            )
    }

    /// Applies a Dynamic Type-scaling rounded bold monospaced-digit style for metric counts.
    func metricValueStyle(_ style: MetricValueStyle = .prominent) -> some View {
        modifier(MetricValueModifier(style: style, monospacedDigits: true))
    }

    /// Applies a Dynamic Type-scaling rounded bold style for short metric text values.
    func metricTextStyle(_ style: MetricValueStyle = .prominent) -> some View {
        modifier(MetricValueModifier(style: style, monospacedDigits: false))
    }
}

/// Semantic scale tiers for numeric and short-text metric values so counts scale
/// with system text size instead of using fixed point sizes.
enum MetricValueStyle: Equatable {
    /// Primary dashboard tile count (e.g. Home summary tiles).
    case hero
    /// Standard board metric count (e.g. Pipeline board tiles).
    case prominent
    /// Compact metric count (e.g. compact Pipeline card tiles on Home).
    case compact
    /// Inline row count (e.g. Pipeline board list rows).
    case inline

    var textStyle: Font.TextStyle {
        switch self {
        case .hero: .largeTitle
        case .prominent: .title
        case .compact: .title3
        case .inline: .callout
        }
    }

    var minimumScaleFactor: CGFloat {
        switch self {
        case .hero, .prominent: 0.65
        case .compact, .inline: 0.75
        }
    }
}

private struct MetricValueModifier: ViewModifier {
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    let style: MetricValueStyle
    let monospacedDigits: Bool

    func body(content: Content) -> some View {
        let baseFont = Font.system(style.textStyle, design: .rounded, weight: .bold)
        let font = monospacedDigits ? baseFont.monospacedDigit() : baseFont
        content
            .font(font)
            .lineLimit(dynamicTypeSize.isAccessibilitySize ? 2 : 1)
            .minimumScaleFactor(style.minimumScaleFactor)
            .fixedSize(horizontal: false, vertical: true)
    }
}

