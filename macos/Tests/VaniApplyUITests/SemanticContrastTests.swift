import AppKit
import SwiftUI
import XCTest
@testable import VaniApply

/// Deterministic WCAG 2.2 SC 1.4.3 / AAA contrast verification for `SemanticTone` and `VaniChrome`
/// semantic tokens across all four macOS appearances (Light, Dark, Increase Contrast Light,
/// Increase Contrast Dark). Runs without opening UI windows or requiring AX trust.
final class SemanticContrastTests: XCTestCase {
    private struct AppearanceCase {
        let name: NSAppearance.Name
        let label: String
        let minimumRatio: Double
        let isHighContrast: Bool
        var isDark: Bool { name == .darkAqua || name == .accessibilityHighContrastDarkAqua }
    }

    private static let appearances: [AppearanceCase] = [
        AppearanceCase(name: .aqua, label: "Light", minimumRatio: 4.5, isHighContrast: false),
        AppearanceCase(name: .darkAqua, label: "Dark", minimumRatio: 4.5, isHighContrast: false),
        AppearanceCase(name: .accessibilityHighContrastAqua, label: "Light Increase Contrast", minimumRatio: 7.0, isHighContrast: true),
        AppearanceCase(name: .accessibilityHighContrastDarkAqua, label: "Dark Increase Contrast", minimumRatio: 7.0, isHighContrast: true),
    ]

    @MainActor
    func testAllSemanticTonesMeetWCAGContrastAcrossAllAppearances() throws {
        for mode in Self.appearances {
            let appearance = try XCTUnwrap(
                NSAppearance(named: mode.name),
                "Expected macOS appearance \(mode.label)"
            )
            let windowBG = try resolveSRGB(NSColor.windowBackgroundColor, in: appearance)
            let controlBG = try resolveSRGB(NSColor.controlBackgroundColor, in: appearance)

            for tone in SemanticTone.allCases {
                // Without the system's Increase Contrast setting, NSAppearance(named:) answers a
                // high-contrast name with plain Aqua, so resolving through it would measure the
                // standard palette. Measure the high-contrast palette itself then.
                let palette = SemanticTone.variant(for: tone, isDark: mode.isDark, isHighContrast: mode.isHighContrast)
                let served = appearance.bestMatch(from: Self.appearances.map(\.name)) == mode.name
                let fg = try resolveSRGB(served ? tone.foregroundNSColor : palette.foreground.nsColor, in: appearance)
                let fill = try resolveSRGB(served ? tone.surfaceFillNSColor : palette.surfaceFill.nsColor, in: appearance)
                let border = try resolveSRGB(served ? tone.borderNSColor : palette.border.nsColor, in: appearance)

                let ratioOnWindow = contrastRatio(fg, windowBG)
                let ratioOnControl = contrastRatio(fg, controlBG)
                let ratioOnWindowSurface = contrastRatio(fg, composite(fill, over: windowBG))
                let ratioOnControlSurface = contrastRatio(fg, composite(fill, over: controlBG))

                XCTAssertGreaterThanOrEqual(
                    ratioOnWindow,
                    mode.minimumRatio,
                    "\(tone.rawValue) foreground on windowBackgroundColor in \(mode.label): \(String(format: "%.2f", ratioOnWindow)):1 < \(mode.minimumRatio):1"
                )
                XCTAssertGreaterThanOrEqual(
                    ratioOnControl,
                    mode.minimumRatio,
                    "\(tone.rawValue) foreground on controlBackgroundColor in \(mode.label): \(String(format: "%.2f", ratioOnControl)):1 < \(mode.minimumRatio):1"
                )
                XCTAssertGreaterThanOrEqual(
                    ratioOnWindowSurface,
                    mode.minimumRatio,
                    "\(tone.rawValue) foreground on tinted windowBackgroundColor surface in \(mode.label): \(String(format: "%.2f", ratioOnWindowSurface)):1 < \(mode.minimumRatio):1"
                )
                XCTAssertGreaterThanOrEqual(
                    ratioOnControlSurface,
                    mode.minimumRatio,
                    "\(tone.rawValue) foreground on tinted controlBackgroundColor surface in \(mode.label): \(String(format: "%.2f", ratioOnControlSurface)):1 < \(mode.minimumRatio):1"
                )

                if mode.isHighContrast {
                    XCTAssertGreaterThanOrEqual(
                        border.a,
                        0.75,
                        "\(tone.rawValue) border alpha in \(mode.label) should be strong (>= 0.75)"
                    )
                } else {
                    XCTAssertLessThan(
                        border.a,
                        0.55,
                        "\(tone.rawValue) border alpha in \(mode.label) should remain subtle (< 0.55)"
                    )
                }
            }
        }
    }

    @MainActor
    func testVaniChromeTokensMeetWCAGContrastAcrossAllAppearances() throws {
        let tokens: [(name: String, color: Color)] = [
            ("warning", .warning),
            ("saved", .saved),
            ("applied", .applied),
            ("problem", .problem),
            ("healthy", .healthy),
            ("semanticInfo", .semanticInfo),
            ("semanticAccent", .semanticAccent),
            ("semanticNeutral", .semanticNeutral),
        ]

        for mode in Self.appearances {
            let appearance = try XCTUnwrap(
                NSAppearance(named: mode.name),
                "Expected macOS appearance \(mode.label)"
            )
            let windowBG = try resolveSRGB(NSColor.windowBackgroundColor, in: appearance)
            let controlBG = try resolveSRGB(NSColor.controlBackgroundColor, in: appearance)

            for token in tokens {
                let fg = try resolveSRGB(NSColor(token.color), in: appearance)
                let ratioOnWindow = contrastRatio(fg, windowBG)
                let ratioOnControl = contrastRatio(fg, controlBG)

                XCTAssertGreaterThanOrEqual(
                    ratioOnWindow,
                    mode.minimumRatio,
                    "VaniChrome.\(token.name) on windowBackgroundColor in \(mode.label): \(String(format: "%.2f", ratioOnWindow)):1 < \(mode.minimumRatio):1"
                )
                XCTAssertGreaterThanOrEqual(
                    ratioOnControl,
                    mode.minimumRatio,
                    "VaniChrome.\(token.name) on controlBackgroundColor in \(mode.label): \(String(format: "%.2f", ratioOnControl)):1 < \(mode.minimumRatio):1"
                )
            }
        }
    }

    @MainActor
    func testExplicitIncreasedColorSchemeContrastEnvironmentForcesHighContrastTokens() throws {
        for (name, label) in [(NSAppearance.Name.aqua, "Light"), (NSAppearance.Name.darkAqua, "Dark")] {
            let appearance = try XCTUnwrap(NSAppearance(named: name))
            let windowBG = try resolveSRGB(NSColor.windowBackgroundColor, in: appearance)

            for tone in SemanticTone.allCases {
                let fg = try resolveSRGB(NSColor(tone.foreground(for: .increased)), in: appearance)
                let fill = try resolveSRGB(NSColor(tone.surfaceFill(for: .increased)), in: appearance)
                let ratio = contrastRatio(fg, composite(fill, over: windowBG))

                XCTAssertGreaterThanOrEqual(
                    ratio,
                    7.0,
                    "\(tone.rawValue).foreground(for: .increased) in \(label) should meet 7.0:1, got \(String(format: "%.2f", ratio)):1"
                )
            }
        }
    }

    // MARK: - WCAG 2.2 sRGB Relative Luminance Helpers

    private struct SRGB {
        let r: CGFloat
        let g: CGFloat
        let b: CGFloat
        let a: CGFloat
    }

    private func resolveSRGB(_ color: NSColor, in appearance: NSAppearance) throws -> SRGB {
        var resolved: SRGB?
        appearance.performAsCurrentDrawingAppearance {
            if let srgb = color.usingColorSpace(.sRGB) {
                var r: CGFloat = 0
                var g: CGFloat = 0
                var b: CGFloat = 0
                var a: CGFloat = 0
                srgb.getRed(&r, green: &g, blue: &b, alpha: &a)
                resolved = SRGB(r: r, g: g, b: b, a: a)
            }
        }
        return try XCTUnwrap(resolved, "Failed to resolve NSColor to sRGB in \(appearance.name.rawValue)")
    }

    private func linearize(_ channel: CGFloat) -> Double {
        let c = Double(min(max(channel, 0), 1))
        return c <= 0.04045 ? c / 12.92 : pow((c + 0.055) / 1.055, 2.4)
    }

    private func relativeLuminance(_ color: SRGB) -> Double {
        0.2126 * linearize(color.r) + 0.7152 * linearize(color.g) + 0.0722 * linearize(color.b)
    }

    private func contrastRatio(_ foreground: SRGB, _ background: SRGB) -> Double {
        let l1 = relativeLuminance(foreground)
        let l2 = relativeLuminance(background)
        return (max(l1, l2) + 0.05) / (min(l1, l2) + 0.05)
    }

    private func composite(_ foreground: SRGB, over background: SRGB) -> SRGB {
        let alpha = min(max(foreground.a, 0), 1)
        return SRGB(
            r: foreground.r * alpha + background.r * (1 - alpha),
            g: foreground.g * alpha + background.g * (1 - alpha),
            b: foreground.b * alpha + background.b * (1 - alpha),
            a: 1.0
        )
    }
}
