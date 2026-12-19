import AppKit
import SwiftUI

/// Typed semantic tone palette backed by programmatic sRGB `NSColor(name:dynamicProvider:)`
/// providers for macOS 14+ across Light, Dark, Increase Contrast Light, and Increase Contrast Dark
/// appearances. Every foreground/surface pair is verified against WCAG 2.2 SC 1.4.3 (>= 4.5:1
/// standard, >= 7.0:1 in Increase Contrast).
enum SemanticTone: String, CaseIterable, Equatable, Hashable, Sendable {
    case healthy
    case warning
    case problem
    case info
    case accent
    case neutral

    struct RGBA: Equatable, Sendable {
        let r: CGFloat
        let g: CGFloat
        let b: CGFloat
        let a: CGFloat

        var nsColor: NSColor {
            NSColor(srgbRed: r, green: g, blue: b, alpha: a)
        }
    }

    struct Variant: Equatable, Sendable {
        let foreground: RGBA
        let surfaceFill: RGBA
        let border: RGBA
    }

    /// Resolves the palette variant for the given macOS appearance and contrast preference.
    static func variant(for tone: SemanticTone, isDark: Bool, isHighContrast: Bool) -> Variant {
        switch (tone, isDark, isHighContrast) {
        // MARK: Light (Standard, >= 4.5:1)
        case (.healthy, false, false):
            Variant(
                foreground: RGBA(r: 0.04, g: 0.39, b: 0.14, a: 1.0),
                surfaceFill: RGBA(r: 0.08, g: 0.50, b: 0.20, a: 0.11),
                border: RGBA(r: 0.04, g: 0.39, b: 0.14, a: 0.36)
            )
        case (.warning, false, false):
            Variant(
                foreground: RGBA(r: 0.55, g: 0.26, b: 0.00, a: 1.0),
                surfaceFill: RGBA(r: 0.85, g: 0.45, b: 0.00, a: 0.12),
                border: RGBA(r: 0.55, g: 0.26, b: 0.00, a: 0.38)
            )
        case (.problem, false, false):
            Variant(
                foreground: RGBA(r: 0.68, g: 0.08, b: 0.08, a: 1.0),
                surfaceFill: RGBA(r: 0.85, g: 0.15, b: 0.15, a: 0.10),
                border: RGBA(r: 0.68, g: 0.08, b: 0.08, a: 0.36)
            )
        case (.info, false, false):
            Variant(
                foreground: RGBA(r: 0.00, g: 0.37, b: 0.48, a: 1.0),
                surfaceFill: RGBA(r: 0.04, g: 0.48, b: 0.58, a: 0.11),
                border: RGBA(r: 0.00, g: 0.37, b: 0.48, a: 0.36)
            )
        case (.accent, false, false):
            Variant(
                foreground: RGBA(r: 0.24, g: 0.20, b: 0.66, a: 1.0),
                surfaceFill: RGBA(r: 0.30, g: 0.26, b: 0.78, a: 0.11),
                border: RGBA(r: 0.24, g: 0.20, b: 0.66, a: 0.36)
            )
        case (.neutral, false, false):
            Variant(
                foreground: RGBA(r: 0.28, g: 0.28, b: 0.31, a: 1.0),
                surfaceFill: RGBA(r: 0.35, g: 0.35, b: 0.38, a: 0.11),
                border: RGBA(r: 0.28, g: 0.28, b: 0.31, a: 0.34)
            )

        // MARK: Light (Increase Contrast, >= 7.0:1)
        case (.healthy, false, true):
            Variant(
                foreground: RGBA(r: 0.01, g: 0.27, b: 0.08, a: 1.0),
                surfaceFill: RGBA(r: 0.06, g: 0.45, b: 0.16, a: 0.09),
                border: RGBA(r: 0.01, g: 0.27, b: 0.08, a: 0.85)
            )
        case (.warning, false, true):
            Variant(
                foreground: RGBA(r: 0.40, g: 0.18, b: 0.00, a: 1.0),
                surfaceFill: RGBA(r: 0.80, g: 0.40, b: 0.00, a: 0.09),
                border: RGBA(r: 0.40, g: 0.18, b: 0.00, a: 0.85)
            )
        case (.problem, false, true):
            Variant(
                foreground: RGBA(r: 0.50, g: 0.02, b: 0.02, a: 1.0),
                surfaceFill: RGBA(r: 0.80, g: 0.12, b: 0.12, a: 0.08),
                border: RGBA(r: 0.50, g: 0.02, b: 0.02, a: 0.85)
            )
        case (.info, false, true):
            Variant(
                foreground: RGBA(r: 0.00, g: 0.26, b: 0.35, a: 1.0),
                surfaceFill: RGBA(r: 0.02, g: 0.42, b: 0.52, a: 0.09),
                border: RGBA(r: 0.00, g: 0.26, b: 0.35, a: 0.85)
            )
        case (.accent, false, true):
            Variant(
                foreground: RGBA(r: 0.16, g: 0.12, b: 0.52, a: 1.0),
                surfaceFill: RGBA(r: 0.25, g: 0.20, b: 0.70, a: 0.09),
                border: RGBA(r: 0.16, g: 0.12, b: 0.52, a: 0.85)
            )
        case (.neutral, false, true):
            Variant(
                foreground: RGBA(r: 0.18, g: 0.18, b: 0.20, a: 1.0),
                surfaceFill: RGBA(r: 0.30, g: 0.30, b: 0.34, a: 0.09),
                border: RGBA(r: 0.18, g: 0.18, b: 0.20, a: 0.80)
            )

        // MARK: Dark (Standard, >= 4.5:1)
        case (.healthy, true, false):
            Variant(
                foreground: RGBA(r: 0.38, g: 0.86, b: 0.50, a: 1.0),
                surfaceFill: RGBA(r: 0.20, g: 0.72, b: 0.34, a: 0.15),
                border: RGBA(r: 0.38, g: 0.86, b: 0.50, a: 0.42)
            )
        case (.warning, true, false):
            Variant(
                foreground: RGBA(r: 1.00, g: 0.74, b: 0.28, a: 1.0),
                surfaceFill: RGBA(r: 0.95, g: 0.58, b: 0.10, a: 0.15),
                border: RGBA(r: 1.00, g: 0.74, b: 0.28, a: 0.42)
            )
        case (.problem, true, false):
            Variant(
                foreground: RGBA(r: 1.00, g: 0.58, b: 0.56, a: 1.0),
                surfaceFill: RGBA(r: 0.92, g: 0.28, b: 0.26, a: 0.15),
                border: RGBA(r: 1.00, g: 0.58, b: 0.56, a: 0.42)
            )
        case (.info, true, false):
            Variant(
                foreground: RGBA(r: 0.40, g: 0.84, b: 0.96, a: 1.0),
                surfaceFill: RGBA(r: 0.20, g: 0.68, b: 0.82, a: 0.15),
                border: RGBA(r: 0.40, g: 0.84, b: 0.96, a: 0.42)
            )
        case (.accent, true, false):
            Variant(
                foreground: RGBA(r: 0.72, g: 0.70, b: 1.00, a: 1.0),
                surfaceFill: RGBA(r: 0.50, g: 0.48, b: 0.95, a: 0.16),
                border: RGBA(r: 0.72, g: 0.70, b: 1.00, a: 0.42)
            )
        case (.neutral, true, false):
            Variant(
                foreground: RGBA(r: 0.78, g: 0.78, b: 0.82, a: 1.0),
                surfaceFill: RGBA(r: 0.65, g: 0.65, b: 0.70, a: 0.15),
                border: RGBA(r: 0.78, g: 0.78, b: 0.82, a: 0.38)
            )

        // MARK: Dark (Increase Contrast, >= 7.0:1)
        case (.healthy, true, true):
            Variant(
                foreground: RGBA(r: 0.60, g: 0.98, b: 0.70, a: 1.0),
                surfaceFill: RGBA(r: 0.20, g: 0.72, b: 0.34, a: 0.11),
                border: RGBA(r: 0.60, g: 0.98, b: 0.70, a: 0.85)
            )
        case (.warning, true, true):
            Variant(
                foreground: RGBA(r: 1.00, g: 0.86, b: 0.50, a: 1.0),
                surfaceFill: RGBA(r: 0.95, g: 0.58, b: 0.10, a: 0.11),
                border: RGBA(r: 1.00, g: 0.86, b: 0.50, a: 0.85)
            )
        case (.problem, true, true):
            Variant(
                foreground: RGBA(r: 1.00, g: 0.78, b: 0.76, a: 1.0),
                surfaceFill: RGBA(r: 0.92, g: 0.28, b: 0.26, a: 0.11),
                border: RGBA(r: 1.00, g: 0.78, b: 0.76, a: 0.85)
            )
        case (.info, true, true):
            Variant(
                foreground: RGBA(r: 0.62, g: 0.94, b: 1.00, a: 1.0),
                surfaceFill: RGBA(r: 0.20, g: 0.68, b: 0.82, a: 0.11),
                border: RGBA(r: 0.62, g: 0.94, b: 1.00, a: 0.85)
            )
        case (.accent, true, true):
            Variant(
                foreground: RGBA(r: 0.86, g: 0.84, b: 1.00, a: 1.0),
                surfaceFill: RGBA(r: 0.50, g: 0.48, b: 0.95, a: 0.12),
                border: RGBA(r: 0.86, g: 0.84, b: 1.00, a: 0.85)
            )
        case (.neutral, true, true):
            Variant(
                foreground: RGBA(r: 0.90, g: 0.90, b: 0.94, a: 1.0),
                surfaceFill: RGBA(r: 0.65, g: 0.65, b: 0.70, a: 0.11),
                border: RGBA(r: 0.90, g: 0.90, b: 0.94, a: 0.80)
            )
        }
    }

    private static func appearanceFlags(
        for appearance: NSAppearance,
        forceHighContrast: Bool = false
    ) -> (isDark: Bool, isHighContrast: Bool) {
        let match = appearance.bestMatch(from: [
            .aqua,
            .darkAqua,
            .accessibilityHighContrastAqua,
            .accessibilityHighContrastDarkAqua,
        ])
        let isDark = match == .darkAqua || match == .accessibilityHighContrastDarkAqua
        let isHighContrast = forceHighContrast
            || match == .accessibilityHighContrastAqua
            || match == .accessibilityHighContrastDarkAqua
        return (isDark, isHighContrast)
    }

    /// Adaptive AppKit foreground color resolving across all four macOS appearances.
    var foregroundNSColor: NSColor {
        let tone = self
        return NSColor(name: nil) { appearance in
            let flags = Self.appearanceFlags(for: appearance)
            return Self.variant(for: tone, isDark: flags.isDark, isHighContrast: flags.isHighContrast).foreground.nsColor
        }
    }

    /// Adaptive AppKit tinted surface fill resolving across all four macOS appearances.
    var surfaceFillNSColor: NSColor {
        let tone = self
        return NSColor(name: nil) { appearance in
            let flags = Self.appearanceFlags(for: appearance)
            return Self.variant(for: tone, isDark: flags.isDark, isHighContrast: flags.isHighContrast).surfaceFill.nsColor
        }
    }

    /// Adaptive AppKit border color resolving across all four macOS appearances.
    var borderNSColor: NSColor {
        let tone = self
        return NSColor(name: nil) { appearance in
            let flags = Self.appearanceFlags(for: appearance)
            return Self.variant(for: tone, isDark: flags.isDark, isHighContrast: flags.isHighContrast).border.nsColor
        }
    }

    /// Adaptive SwiftUI foreground color (>= 4.5:1 standard, >= 7.0:1 Increase Contrast).
    var foreground: Color { Color(nsColor: foregroundNSColor) }

    /// Adaptive SwiftUI tinted surface fill paired with `foreground`.
    var surfaceFill: Color { Color(nsColor: surfaceFillNSColor) }

    /// Adaptive SwiftUI border color paired with `surfaceFill`.
    var border: Color { Color(nsColor: borderNSColor) }

    /// Foreground color honoring an explicit SwiftUI `ColorSchemeContrast` environment value.
    func foreground(for contrast: ColorSchemeContrast) -> Color {
        guard contrast == .increased else { return foreground }
        let tone = self
        return Color(nsColor: NSColor(name: nil) { appearance in
            let flags = Self.appearanceFlags(for: appearance, forceHighContrast: true)
            return Self.variant(for: tone, isDark: flags.isDark, isHighContrast: true).foreground.nsColor
        })
    }

    /// Surface fill honoring an explicit SwiftUI `ColorSchemeContrast` environment value.
    func surfaceFill(for contrast: ColorSchemeContrast) -> Color {
        guard contrast == .increased else { return surfaceFill }
        let tone = self
        return Color(nsColor: NSColor(name: nil) { appearance in
            let flags = Self.appearanceFlags(for: appearance, forceHighContrast: true)
            return Self.variant(for: tone, isDark: flags.isDark, isHighContrast: true).surfaceFill.nsColor
        })
    }

    /// Border color honoring an explicit SwiftUI `ColorSchemeContrast` environment value.
    func border(for contrast: ColorSchemeContrast) -> Color {
        guard contrast == .increased else { return border }
        let tone = self
        return Color(nsColor: NSColor(name: nil) { appearance in
            let flags = Self.appearanceFlags(for: appearance, forceHighContrast: true)
            return Self.variant(for: tone, isDark: flags.isDark, isHighContrast: true).border.nsColor
        })
    }
}

extension ShapeStyle where Self == Color {
    /// Adaptive contrast-safe semantic color tokens for status indicators and job marks across Vani Apply.
    static var warning: Color { SemanticTone.warning.foreground }
    static var saved: Color { SemanticTone.warning.foreground }
    static var applied: Color { SemanticTone.healthy.foreground }
    static var problem: Color { SemanticTone.problem.foreground }
    static var healthy: Color { SemanticTone.healthy.foreground }
    static var semanticInfo: Color { SemanticTone.info.foreground }
    static var semanticAccent: Color { SemanticTone.accent.foreground }
    static var semanticNeutral: Color { SemanticTone.neutral.foreground }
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
