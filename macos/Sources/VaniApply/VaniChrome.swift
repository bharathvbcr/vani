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
}
