import SwiftUI
import WatchtowerCore

/// Home's "Not set up" card (module surfaces spec, C120): two places side by
/// side, then "N more", which opens the rest in place. Leaving Home folds it.
struct HomeModulesCard: View {
    let rows: HomeModuleRows
    let store: ModuleStateStore
    let onConnect: () -> Void
    @State private var isUnfolded: Bool

    init(rows: HomeModuleRows, store: ModuleStateStore, isUnfolded: Bool = false, onConnect: @escaping () -> Void) {
        self.rows = rows
        self.store = store
        self.onConnect = onConnect
        _isUnfolded = State(initialValue: isUnfolded)
    }

    var body: some View {
        HomeZone(title: "Not set up") {
            if rows.more > 0 {
                Button(isUnfolded ? "Show less" : "\(rows.more) more") { isUnfolded.toggle() }
                    // Reaches into the card's own padding, so the header is as
                    // low as its title and the card keeps to 15% of Home.
                    .padding(.vertical, -Spacing.small)
            }
        } content: {
            HomeModulesLayout(columnSpacing: Spacing.page, rowSpacing: Spacing.medium) {
                if let sentence = rows.connect {
                    connectRow(sentence)
                }
                ForEach(rows.shown(isUnfolded: isUnfolded)) { row in
                    ModuleNotSetUpView(row: row, store: store, size: .compact)
                        // The folded card stays one line of rows high: a long
                        // reason is cut, and whole in the tooltip.
                        .lineLimit(isUnfolded ? nil : 1)
                        .help(store.errors[row.id] ?? "")
                        .accessibilityElement(children: .contain)
                        .accessibilityLabel(row.name)
                }
            }
            .homeZoneInset()
        }
    }

    /// Looks like a compact `ModuleNotSetUpView`, without Remove: it is a
    /// step, not a module (C122).
    private func connectRow(_ sentence: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            VStack(alignment: .leading, spacing: Spacing.tight) {
                Text("Connect your sources").font(.callout.weight(.medium))
                Text(sentence).font(.caption).foregroundStyle(.secondary).lineLimit(2)
            }
            Spacer(minLength: Spacing.regular)
            Button("Connect", action: onConnect).buttonStyle(.kitSecondary)
        }
        .controlSize(.small)
    }
}

/// Rows in two equal columns while the card is as wide as Home's two-column
/// grid, else in one.
struct HomeModulesLayout: Layout {
    var columnSpacing: CGFloat
    var rowSpacing: CGFloat

    /// What the card (`HomeZone`, `homeZoneInset`) takes from its width.
    private static let cardInsets = 2 * (Spacing.small + Spacing.regular)

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache _: inout ()) -> CGSize {
        let width = proposal.width.flatMap { $0.isFinite ? $0 : nil } ?? HomeContent.twoColumnWidth - Self.cardInsets
        return CGSize(width: width, height: frames(width: width, subviews: subviews).map(\.maxY).max() ?? 0)
    }

    func placeSubviews(in bounds: CGRect, proposal _: ProposedViewSize, subviews: Subviews, cache _: inout ()) {
        for (subview, frame) in zip(subviews, frames(width: bounds.width, subviews: subviews)) {
            subview.place(
                at: CGPoint(x: bounds.minX + frame.minX, y: bounds.minY + frame.minY), anchor: .topLeading,
                proposal: ProposedViewSize(frame.size))
        }
    }

    private func frames(width: CGFloat, subviews: Subviews) -> [CGRect] {
        frames(width: width, count: subviews.count) { index, columnWidth in
            subviews[index].sizeThatFits(ProposedViewSize(width: columnWidth, height: nil)).height
        }
    }

    /// Row by row, each as tall as its taller side. Pure, so it is testable
    /// without a layout pass.
    func frames(width: CGFloat, count: Int, height: (Int, CGFloat) -> CGFloat) -> [CGRect] {
        let columns = HomeColumnsLayout.isTwoColumn(width + Self.cardInsets) ? 2 : 1
        let columnWidth = (width - columnSpacing * CGFloat(columns - 1)) / CGFloat(columns)
        var frames: [CGRect] = []
        var y: CGFloat = 0
        for first in stride(from: 0, to: count, by: columns) {
            let heights = (first..<min(first + columns, count)).map { height($0, columnWidth) }
            for (column, rowHeight) in heights.enumerated() {
                let x = CGFloat(column) * (columnWidth + columnSpacing)
                frames.append(CGRect(x: x, y: y, width: columnWidth, height: rowHeight))
            }
            y += (heights.max() ?? 0) + rowSpacing
        }
        return frames
    }
}

extension AppState {
    var homeModuleRows: HomeModuleRows? {
        HomeModuleRows.make(
            notSetUp: modules.notSetUp, nextStep: modules.tryModule,
            gettingReady: homeCenter.snapshot?.gettingReady ?? .hidden,
            asksForAI: HomeBackgroundAICard.make(backgroundAI)?.actionTitle != nil,
            hasWorkbench: workbenchesViewModel?.summaries.isEmpty == false, showsWatchman: showsWatchmanOnHome,
            connected: featureVisibility.connectedSources, policy: managedPolicy.policy)
    }

    var showsWatchmanOnHome: Bool {
        guard let snapshot = homeCenter.snapshot else { return false }
        return HomeModuleRows.showsWatchman(
            presence: modules.presence(.watchman), isRemoved: modules.isRemoved(.watchman),
            off: snapshot.watchmanOff, failed: snapshot.watchmanFailed)
    }
}
