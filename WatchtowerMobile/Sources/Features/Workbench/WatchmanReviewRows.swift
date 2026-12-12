import SwiftUI
import WatchtowerKit

/// Who approves the design, the spec and the plan: a row per document, Me | Watchman (watchman-checkpoints mockup 5).
/// The setup card, the Watchman section and the hand-over sheet draw it, and so can the project's setup page; each
/// passes its own selection and what a tap does. A nil selection picks no segment: either one is a tap that sets it.
struct WatchmanReviewRows: View {
    let docs: [WatchmanReviewDoc]
    let selection: (WatchmanReviewDoc) -> WatchmanReviewer?
    var isEnabled = true
    let select: (WatchmanReviewDoc, WatchmanReviewer) -> Void

    /// The segments' column, as in the mockup.
    static let segmentsWidth: CGFloat = 150

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(docs, id: \.self) { doc in
                WatchmanReviewRow(doc: doc, selection: selection(doc), isEnabled: isEnabled) { select(doc, $0) }
            }
        }
    }
}

private struct WatchmanReviewRow: View {
    let doc: WatchmanReviewDoc
    let selection: WatchmanReviewer?
    let isEnabled: Bool
    let select: (WatchmanReviewer) -> Void
    @State private var taps = 0
    @Environment(\.dynamicTypeSize) private var typeSize

    var body: some View {
        // At an accessibility text size the name takes the whole width and the segments go under it.
        let layout = typeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: Spacing.small))
            : AnyLayout(HStackLayout(spacing: Spacing.regular))
        layout {
            VStack(alignment: .leading, spacing: 0) {
                Text(WatchmanText.reviewDoc(doc)).font(.subheadline)
                Text(WatchmanText.reviewCaption(doc)).font(TypeScale.meta).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityElement(children: .combine)
            WatchmanSegments(
                values: [WatchmanReviewer.me, .watchman], title: WatchmanText.reviewer,
                label: WatchmanText.reviewDoc(doc), selection: selection, taps: taps
            ) { value in
                taps += 1
                select(value)
            }
            .frame(width: typeSize.isAccessibilitySize ? nil : WatchmanReviewRows.segmentsWidth)
            .disabled(!isEnabled)
        }
    }
}
