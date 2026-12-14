import DesignKit
import SwiftUI
import WatchtowerCore

/// Who approves designs, specs and plans: one row per document, its name and
/// what it covers on the left, Me | Watchman on the right. The hand-over
/// sheet, the setup card and Project setup draw it; each says what a pick
/// does (`onPick`).
struct WatchmanReviewRows: View {
    let docs: [WatchmanReviewDoc]
    /// A row's selected segment; nil while nothing is read.
    let selection: (WatchmanReviewDoc) -> WatchmanReviewer?
    let onPick: (WatchmanReviewDoc, WatchmanReviewer) -> Void

    private typealias Copy = WatchmanSetupCopy

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            ForEach(docs, id: \.self) { doc in
                HStack(alignment: .center, spacing: Spacing.medium) {
                    VStack(alignment: .leading, spacing: Spacing.tight) {
                        Text(Copy.reviewDoc(doc)).font(.callout)
                        Text(Copy.reviewDocCaption(doc)).font(.caption).foregroundStyle(.secondary)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    picker(doc).fixedSize()
                }
            }
        }
    }

    private func picker(_ doc: WatchmanReviewDoc) -> some View {
        KitSegmentedPicker(
            title: Copy.reviewDoc(doc),
            selection: Binding(get: { selection(doc) }, set: { if let reviewer = $0 { onPick(doc, reviewer) } }),
            segments: WatchmanReviewer.allCases.map { KitSegment(value: $0, title: Copy.reviewer($0)) }
        )
    }
}

/// The hand-over sheet's "who approves", above who merges: the rows the
/// project has not stored, the one line once it has all three, or the read
/// failure with Retry (Hand over waits for a good one).
struct WatchmanSheetReviews: View {
    let model: WatchmanArmSheetModel
    let busy: Bool
    let onProjectSettings: (() -> Void)?
    let onRetry: () -> Void

    private typealias Copy = WatchmanArmingCopy
    static let icon = "checkmark.square"

    var body: some View {
        if model.reviews != .none {
            HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
                Image(systemName: Self.icon).foregroundStyle(.secondary).frame(width: IconSize.composer)
                VStack(alignment: .leading, spacing: Spacing.small) { content }
            }
        }
    }

    @ViewBuilder private var content: some View {
        switch model.reviews {
        case .none:
            EmptyView()
        case let .ask(missing, hint):
            Text(Copy.reviewsQuestion).font(.callout.weight(.semibold))
            WatchmanReviewRows(docs: missing, selection: { model.reviewPick($0) }, onPick: { model.pickReview($0, $1) })
                .disabled(busy)
            if let hint {
                Text(hint).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        case let .fixed(choice):
            Text(WatchmanSetupCopy.approvalsLine(choice)).font(.callout).fixedSize(horizontal: false, vertical: true)
            if let onProjectSettings { WatchmanProjectSettingsLink(busy: busy, action: onProjectSettings) }
        case let .unread(error):
            Text(Copy.reviewsUnread(error)).font(.callout).fixedSize(horizontal: false, vertical: true)
            Button(Copy.retry, action: onRetry)
                .buttonStyle(.kitQuiet)
                .disabled(busy)
        }
    }
}

/// "Project settings ›" under a line of the hand-over sheet.
struct WatchmanProjectSettingsLink: View {
    let busy: Bool
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            HStack(spacing: Spacing.tight) {
                Text(WatchmanArmingCopy.projectSettings)
                Image(systemName: "chevron.right")
            }
        }
        .buttonStyle(.kitQuiet)
        .disabled(busy)
    }
}
