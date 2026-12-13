import SwiftUI

/// Lays items out in rows, wrapping at the proposed width and vertically centering items within each row.
struct WrapLayout: Layout {
    var spacing: CGFloat = 4
    var rowSpacing: CGFloat? = nil

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let rows = arrange(proposal.width ?? .infinity, subviews)
        let vSpacing = rowSpacing ?? spacing
        let width = rows.map(\.width).max() ?? 0
        let height = rows.map(\.height).reduce(0, +) + vSpacing * CGFloat(max(rows.count - 1, 0))
        return CGSize(width: width, height: height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let vSpacing = rowSpacing ?? spacing
        var y = bounds.minY
        for row in arrange(bounds.width, subviews) {
            var x = bounds.minX
            for item in row.items {
                let dy = (row.height - item.size.height) / 2
                subviews[item.index].place(
                    at: CGPoint(x: x, y: y + dy),
                    proposal: ProposedViewSize(item.size)
                )
                x += item.size.width + spacing
            }
            y += row.height + vSpacing
        }
    }

    private struct PlacedItem {
        let index: Int
        let size: CGSize
    }

    private struct Row {
        var items: [PlacedItem] = []
        var width: CGFloat = 0
        var height: CGFloat = 0
    }

    private func measure(_ subview: LayoutSubview, maxWidth: CGFloat) -> CGSize {
        let natural = subview.sizeThatFits(.unspecified)
        guard maxWidth.isFinite, natural.width > maxWidth else { return natural }
        return subview.sizeThatFits(ProposedViewSize(width: max(maxWidth, 0), height: nil))
    }

    private func arrange(_ maxWidth: CGFloat, _ subviews: Subviews) -> [Row] {
        var rows: [Row] = [Row()]
        for i in subviews.indices {
            let size = measure(subviews[i], maxWidth: maxWidth)
            let needed = rows[rows.count - 1].items.isEmpty ? size.width : rows[rows.count - 1].width + spacing + size.width
            if needed > maxWidth, !rows[rows.count - 1].items.isEmpty {
                rows.append(Row())
            }
            var r = rows[rows.count - 1]
            r.width = r.items.isEmpty ? size.width : r.width + spacing + size.width
            r.height = max(r.height, size.height)
            r.items.append(PlacedItem(index: i, size: size))
            rows[rows.count - 1] = r
        }
        return rows.filter { !$0.items.isEmpty }
    }
}

/// Shared resizable modal sheet chrome with a fixed header, vertically scrollable body,
/// and a pinned footer separated by dividers.
struct AdaptiveSheetContainer<Header: View, Content: View, Footer: View>: View {
    let minWidth: CGFloat
    let idealWidth: CGFloat
    let minHeight: CGFloat
    let idealHeight: CGFloat
    let contentPadding: EdgeInsets
    let scrollsBody: Bool
    let header: Header
    let content: Content
    let footer: Footer

    init(
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        @ViewBuilder header: () -> Header,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footer: () -> Footer
    ) {
        self.minWidth = minWidth
        self.idealWidth = idealWidth
        self.minHeight = minHeight
        self.idealHeight = idealHeight
        self.contentPadding = contentPadding
        self.scrollsBody = scrollsBody
        self.header = header()
        self.content = content()
        self.footer = footer()
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            VStack(alignment: .leading, spacing: 6) {
                header
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 20)
            .padding(.top, 16)
            .padding(.bottom, 12)

            Divider()

            if scrollsBody {
                ScrollView {
                    VStack(alignment: .leading, spacing: 12) {
                        content
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(contentPadding)
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            } else {
                content
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }

            Divider()

            VStack(alignment: .leading, spacing: 8) {
                footer
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 20)
            .padding(.vertical, 12)
            .background(.background)
        }
        .frame(minWidth: minWidth, idealWidth: idealWidth, minHeight: minHeight, idealHeight: idealHeight)
    }
}

/// Enforced modal sheet wrapper that composes `AdaptiveSheetContainer`, a built-in inline error
/// slot wired to `.sheetErrorScope`, and a pinned footer with an Escape-bound dismiss button.
struct AdaptiveModalSheet<Header: View, Content: View, FooterLeading: View, PrimaryAction: View>: View {
    @Environment(\.dismiss) private var dismiss
    let minWidth: CGFloat
    let idealWidth: CGFloat
    let minHeight: CGFloat
    let idealHeight: CGFloat
    let contentPadding: EdgeInsets
    let scrollsBody: Bool
    let dismissLabel: String
    let dismissRole: ButtonRole?
    let dismissAccessibilityIdentifier: String?
    let onDismiss: (() -> Void)?
    let externalError: Binding<String?>?
    let header: Header
    let content: Content
    let footerLeading: FooterLeading
    let primaryAction: PrimaryAction
    @State private var scopedError: String?

    init(
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Cancel",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder header: () -> Header,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footerLeading: () -> FooterLeading,
        @ViewBuilder primaryAction: () -> PrimaryAction
    ) {
        self.minWidth = minWidth
        self.idealWidth = idealWidth
        self.minHeight = minHeight
        self.idealHeight = idealHeight
        self.contentPadding = contentPadding
        self.scrollsBody = scrollsBody
        self.dismissLabel = dismissLabel
        self.dismissRole = dismissRole
        self.dismissAccessibilityIdentifier = dismissAccessibilityIdentifier
        self.onDismiss = onDismiss
        self.externalError = error
        self.header = header()
        self.content = content()
        self.footerLeading = footerLeading()
        self.primaryAction = primaryAction()
    }

    private var effectiveError: Binding<String?> {
        externalError ?? $scopedError
    }

    var body: some View {
        AdaptiveSheetContainer(
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody
        ) {
            header
        } content: {
            if scrollsBody {
                content
                if let message = effectiveError.wrappedValue {
                    InlineErrorBanner(message: message) {
                        effectiveError.wrappedValue = nil
                    }
                }
            } else {
                VStack(alignment: .leading, spacing: 0) {
                    content
                    if let message = effectiveError.wrappedValue {
                        InlineErrorBanner(message: message) {
                            effectiveError.wrappedValue = nil
                        }
                        .padding(.horizontal, 20)
                        .padding(.vertical, 10)
                    }
                }
            }
        } footer: {
            HStack(alignment: .center, spacing: 8) {
                footerLeading
                Spacer(minLength: 8)
                dismissButton
                primaryAction
            }
        }
        .sheetErrorScope(effectiveError)
    }

    @ViewBuilder
    private var dismissButton: some View {
        let button = Button(dismissLabel, role: dismissRole) {
            if let onDismiss {
                onDismiss()
            } else {
                dismiss()
            }
        }
        .keyboardShortcut(.cancelAction)

        if let dismissAccessibilityIdentifier {
            button.accessibilityIdentifier(dismissAccessibilityIdentifier)
        } else {
            button
        }
    }
}

extension AdaptiveModalSheet where FooterLeading == EmptyView {
    init(
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Cancel",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder header: () -> Header,
        @ViewBuilder content: () -> Content,
        @ViewBuilder primaryAction: () -> PrimaryAction
    ) {
        self.init(
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            header: header,
            content: content,
            footerLeading: { EmptyView() },
            primaryAction: primaryAction
        )
    }
}

extension AdaptiveModalSheet where PrimaryAction == EmptyView {
    init(
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Done",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder header: () -> Header,
        @ViewBuilder content: () -> Content,
        @ViewBuilder footerLeading: () -> FooterLeading
    ) {
        self.init(
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            header: header,
            content: content,
            footerLeading: footerLeading,
            primaryAction: { EmptyView() }
        )
    }
}

extension AdaptiveModalSheet where FooterLeading == EmptyView, PrimaryAction == EmptyView {
    init(
        minWidth: CGFloat = 420,
        idealWidth: CGFloat = 560,
        minHeight: CGFloat = 300,
        idealHeight: CGFloat = 460,
        contentPadding: EdgeInsets = EdgeInsets(top: 12, leading: 20, bottom: 12, trailing: 20),
        scrollsBody: Bool = true,
        dismissLabel: String = "Done",
        dismissRole: ButtonRole? = .cancel,
        dismissAccessibilityIdentifier: String? = nil,
        onDismiss: (() -> Void)? = nil,
        error: Binding<String?>? = nil,
        @ViewBuilder header: () -> Header,
        @ViewBuilder content: () -> Content
    ) {
        self.init(
            minWidth: minWidth,
            idealWidth: idealWidth,
            minHeight: minHeight,
            idealHeight: idealHeight,
            contentPadding: contentPadding,
            scrollsBody: scrollsBody,
            dismissLabel: dismissLabel,
            dismissRole: dismissRole,
            dismissAccessibilityIdentifier: dismissAccessibilityIdentifier,
            onDismiss: onDismiss,
            error: error,
            header: header,
            content: content,
            footerLeading: { EmptyView() },
            primaryAction: { EmptyView() }
        )
    }
}
