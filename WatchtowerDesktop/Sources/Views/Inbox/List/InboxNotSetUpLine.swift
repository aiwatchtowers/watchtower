import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// "Not set up: Idea finder, Track my threads" and **Show**, the last line of
/// the Inbox's list (quiet start spec §2.4): the modules whose results come
/// here and that have no tab of their own. **Show** opens their rows in
/// place. Drawn by the Mac, not a part of the feed.
struct InboxNotSetUpLine: View {
    static let moduleIDs: Set<ModuleID> = [.morningBrief, .ideaFinder, .trackMyThreads]
    /// Narrower, the sentence beside Try and Remove would be a thin column.
    private static let compactRowWidth: CGFloat = 340

    let store: ModuleStateStore
    let setupState: FeedSetup?
    let panelWidth: CGFloat
    /// The rows are open: they are to be brought into view.
    let onUnfold: () -> Void
    @State private var isUnfolded: Bool

    init(
        store: ModuleStateStore,
        setupState: FeedSetup?,
        panelWidth: CGFloat,
        isUnfolded: Bool = false,
        onUnfold: @escaping () -> Void = {}
    ) {
        self.store = store
        self.setupState = setupState
        self.panelWidth = panelWidth
        self.onUnfold = onUnfold
        _isUnfolded = State(initialValue: isUnfolded)
    }

    /// None before the Inbox is set up or its setup skipped, and none while
    /// the tower does not say.
    static func modules(store: ModuleStateStore, setupState: FeedSetup?) -> [ModuleRow] {
        guard let setupState, !setupState.isNew else { return [] }
        return store.notSetUp.filter { moduleIDs.contains($0.id) }
    }

    static func rowSize(panelWidth: CGFloat) -> ModuleNotSetUpView.Size {
        panelWidth < compactRowWidth ? .stacked : .compact
    }

    var body: some View {
        let modules = Self.modules(store: store, setupState: setupState)
        if !modules.isEmpty {
            VStack(alignment: .leading, spacing: Spacing.medium) {
                header(modules)
                if isUnfolded {
                    ForEach(modules) { row in
                        ModuleNotSetUpView(row: row, store: store, size: Self.rowSize(panelWidth: panelWidth), sentenceLines: nil)
                            .accessibilityElement(children: .contain)
                            .accessibilityLabel(row.name)
                    }
                }
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.top, Spacing.regular)
            .onChange(of: isUnfolded) { _, isOpen in
                if isOpen { onUnfold() }
            }
        }
    }

    private func header(_ modules: [ModuleRow]) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: Spacing.regular) {
            Text(isUnfolded ? "Not set up" : "Not set up: \(modules.map(\.name).joined(separator: ", "))")
                .font(isUnfolded ? .caption.weight(.semibold) : .caption)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
            Button(isUnfolded ? "Show less" : "Show") { isUnfolded.toggle() }
                .buttonStyle(.kitQuiet)
                .font(.caption)
                .help(isUnfolded ? "Hide what is not set up" : "Show what is not set up")
        }
    }
}
