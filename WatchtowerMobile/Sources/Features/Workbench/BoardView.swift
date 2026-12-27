import SwiftUI

/// The board segment (#1781): a search field, one row of quick filters
/// (Waiting for me, Sessions running, High, Blocked, All, Done, Archive)
/// over the target tree in the owner's lanes; a row opens the target's
/// detail. New targets the phone sent show on top until the Mac has added
/// them.
struct BoardView: View {
    let replica: WorkbenchReplicaModel
    let writer: BoardWriter
    let workbenchID: Int64
    let now: Date
    @Environment(AppEnvironment.self) private var env
    @Environment(\.columnMode) private var mode
    /// The owner's chip; nil = the opening filter (`BoardFilter.opening`).
    @State private var chosen: BoardFilter?
    @State private var query: String
    @State private var sendError: String?
    /// The Workbench path's board (`WorkbenchView` on the path): the filter and search outlive a fold, kept per
    /// workbench in `AppNavigation.workbenchBoards`.
    private let remembers: Bool

    init(
        replica: WorkbenchReplicaModel,
        writer: BoardWriter,
        workbenchID: Int64,
        now: Date,
        filter: BoardFilter? = nil,
        query: String = "",
        remembers: Bool = false
    ) {
        self.replica = replica
        self.writer = writer
        self.workbenchID = workbenchID
        self.now = now
        _chosen = State(initialValue: filter)
        _query = State(initialValue: query)
        self.remembers = remembers
    }

    var body: some View {
        let board = BoardModel(workbenchID: workbenchID, snapshot: replica.snapshot, filter: chosen, query: query, now: now)
        let folds = board.folds ? env.boardFolds.folds(hubID: env.activeHubID, workbenchID: workbenchID) : nil
        ScrollViewReader { proxy in
            scroll(board, folds: folds)
                // A fold builds the board again: with the filter and search it had, at the card the detail shows
                // (iPhone Duo spec §5).
                .onAppear {
                    let kept = restoreMemory()
                    scrollToOpened(proxy, filter: kept.filter, query: kept.query)
                }
                .onChange(of: chosen) { rememberMemory() }
                .onChange(of: query) { rememberMemory() }
                .onChange(of: workbenchID) { rememberMemory() }
        }
    }

    /// The filter and search this workbench's board last had, put back; what the board shows now.
    private func restoreMemory() -> BoardMemory {
        guard remembers else { return BoardMemory(filter: chosen, query: query) }
        guard let kept = env.navigation.workbenchBoards[workbenchID] else {
            rememberMemory()
            return BoardMemory(filter: chosen, query: query)
        }
        chosen = kept.filter
        query = kept.query
        return kept
    }

    private func rememberMemory() {
        let memory = BoardMemory(filter: chosen, query: query)
        guard remembers, env.navigation.workbenchBoards[workbenchID] != memory else { return }
        env.navigation.workbenchBoards[workbenchID] = memory
    }

    /// The target the detail column shows, while the board is beside the detail: the lane and the groups that hold
    /// its card open (under All) and the board scrolls to the card. A card the filter or search hides stays hidden:
    /// the owner's filter is never changed for it.
    private func scrollToOpened(_ proxy: ScrollViewProxy, filter: BoardFilter?, query: String) {
        guard mode != .stack, case let .target(route)? = env.navigation.workbenchDetailPath.first else { return }
        let board = BoardModel(workbenchID: workbenchID, snapshot: replica.snapshot, filter: filter, query: query, now: now)
        guard let (lane, groups) = board.lanes.lazy.compactMap({ lane in
            Self.groups(holding: route.id, in: lane.nodes).map { (lane, $0) }
        }).first else { return }
        if board.folds {
            let folds = env.boardFolds.folds(hubID: env.activeHubID, workbenchID: workbenchID)
            let closed = groups.filter { !folds.isGroupOpen($0) }
            if !folds.isLaneOpen(lane) || !closed.isEmpty {
                updateFolds { folds in
                    if !folds.isLaneOpen(lane) { folds.toggleLane(lane) }
                    for id in closed { folds.toggleGroup(id) }
                }
            }
        }
        // After the rows are laid out: a lazy stack finds only the rows it has built, so the lane's row first, then
        // the card inside it.
        Task {
            proxy.scrollTo(WorkbenchRowAnchor.lane(lane.id), anchor: .top)
            await Task.yield()
            proxy.scrollTo(WorkbenchRowAnchor.target(route.id), anchor: .center)
        }
    }

    /// The groups above the card `id`, outermost first; nil when no node under `nodes` is it.
    private static func groups(holding id: Int64, in nodes: [BoardNode]) -> [Int64]? {
        for node in nodes {
            if node.id == id { return [] }
            if let below = groups(holding: id, in: node.children) { return [node.id] + below }
        }
        return nil
    }

    private func scroll(_ board: BoardModel, folds: BoardFolds?) -> some View {
        ScrollView {
            LazyVStack(alignment: .leading, spacing: Spacing.regular) {
                // The board's search: title, #number or branch (#1781).
                SearchField(prompt: BoardModel.searchPrompt, query: $query)
                if board.isSearching {
                    if let caption = board.searchCaption {
                        Text(caption)
                            .font(TypeScale.meta)
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, Spacing.small)
                    }
                } else {
                    chips(board)
                }
                if !board.pendingCreates.isEmpty {
                    SectionHeader("New targets")
                    writes(board.pendingCreates)
                }
                if !board.unplacedReplies.isEmpty {
                    SectionHeader("Replies")
                    writes(board.unplacedReplies)
                }
                if let empty = board.emptyText {
                    Text(empty)
                        .foregroundStyle(.secondary)
                        .padding(.horizontal, Spacing.small)
                }
                // One lazy row per lane: with the lane's header and cards as separate lazy rows, a card that is in
                // both the old and the new filter kept the old filter's tree (its children, no fold) after a chip
                // change.
                ForEach(board.lanes) { lane in
                    VStack(alignment: .leading, spacing: Spacing.regular) {
                        laneView(lane, folds: folds)
                    }
                    .id(WorkbenchRowAnchor.lane(lane.id))
                }
            }
            .padding(.horizontal, Spacing.large)
            .padding(.bottom, Spacing.large)
        }
        .scrollDismissesKeyboard(.immediately)
        .background(Color(.systemBackground))
        .alert("Couldn't dismiss", isPresented: Binding(get: { sendError != nil }, set: { if !$0 { sendError = nil } })) {
            Button("OK", role: .cancel) {}
        } message: {
            Text(sendError ?? "")
        }
    }

    private func writes(_ rows: [BoardWriteRow]) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            ForEach(Array(rows.enumerated()), id: \.element.id) { index, row in
                if index > 0 { CardRowDivider() }
                BoardWriteRowView(row: row, onApplyAnyway: { _ in }, onDismiss: dismiss)
            }
        }
        .card()
    }

    /// A lane (mockup 5): its title and count, then its cards. Under All
    /// (`folds` set) the header folds the lane, remembered; Backlog and Done
    /// start folded.
    @ViewBuilder
    private func laneView(_ lane: BoardLane, folds: BoardFolds?) -> some View {
        if let folds {
            let isOpen = folds.isLaneOpen(lane)
            Button {
                withAnimation(Motion.toggle) { updateFolds { $0.toggleLane(lane) } }
            } label: {
                HStack(spacing: Spacing.regular) {
                    Text(lane.title).font(TypeScale.laneHeader).foregroundStyle(.primary)
                    Text("\(lane.nodes.count)").font(TypeScale.laneHeader).monospacedDigit().foregroundStyle(.secondary)
                    Spacer(minLength: 0)
                    Image(systemName: isOpen ? "chevron.down" : "chevron.right")
                        .font(TypeScale.meta)
                        .foregroundStyle(.secondary)
                }
                .padding(SectionHeader.insets)
                .frame(minHeight: PhoneMetrics.minTouch)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(SectionHeader.spokenLabel(lane.title, count: lane.nodes.count))
            .accessibilityValue(isOpen ? "Expanded" : "Collapsed")
            if isOpen {
                ForEach(lane.nodes) { nodeView($0, folds: folds) }
            }
        } else {
            SectionHeader(lane.title, count: lane.nodes.count, style: .lane)
            ForEach(lane.nodes) { nodeView($0, folds: nil) }
        }
    }

    private func nodeView(_ node: BoardNode, folds: BoardFolds?) -> BoardNodeView {
        BoardNodeView(node: node, folds: folds, onToggle: toggleGroup, onApplyAnyway: applyAnyway, onDismiss: dismiss)
    }

    /// Yes on a card's conflict prompt.
    private func applyAnyway(_ row: BoardWriteRow) {
        Task {
            do {
                try await writer.applyAnyway(row)
            } catch {
                sendError = BoardWriteText.sendError(error)
            }
        }
    }

    private func toggleGroup(_ id: Int64) {
        withAnimation(Motion.toggle) { updateFolds { $0.toggleGroup(id) } }
    }

    private func updateFolds(_ change: (inout BoardFolds) -> Void) {
        env.boardFolds.update(hubID: env.activeHubID, workbenchID: workbenchID, change)
    }

    private func dismiss(_ row: BoardWriteRow) {
        do {
            try writer.dismiss(row)
        } catch {
            sendError = BoardWriteText.sendError(error)
        }
    }

    /// B1: the chips in one row when they fit, else a horizontal scroll whose
    /// trailing 24 pt fade shows that they scroll; the shown filter is
    /// scrolled into view (#1781: the opening filter may be off the edge).
    private func chips(_ board: BoardModel) -> some View {
        ViewThatFits(in: .horizontal) {
            chipRow(board)
            ScrollViewReader { proxy in
                ScrollView(.horizontal, showsIndicators: false) {
                    chipRow(board)
                }
                .onAppear { proxy.scrollTo(board.filter, anchor: .center) }
                .onChange(of: board.filter) { _, shown in
                    withAnimation(Motion.toggle) { proxy.scrollTo(shown, anchor: .center) }
                }
            }
            .mask {
                HStack(spacing: 0) {
                    Color.black
                    LinearGradient(colors: [.black, .clear], startPoint: .leading, endPoint: .trailing).frame(width: Spacing.wide)
                }
            }
        }
    }

    private func chipRow(_ board: BoardModel) -> some View {
        HStack(spacing: 0) {
            ForEach(BoardFilter.allCases) { chip in
                FilterChip(title: chip.title, count: board.count(chip), isSelected: chip == board.filter) {
                    chosen = chip
                }
                .id(chip)
            }
        }
    }
}

/// One tree node: a board card; a node with visible children shows them
/// indented under it. Under All (`folds` set) its chevron folds them,
/// remembered, folded until opened; elsewhere every match shows open.
struct BoardNodeView: View {
    @Environment(AppEnvironment.self) private var env

    let node: BoardNode
    let folds: BoardFolds?
    let onToggle: (Int64) -> Void
    /// A card's refused write (`BoardNode.caption`): Yes on a conflict, and Dismiss.
    var onApplyAnyway: (BoardWriteRow) -> Void = { _ in }
    var onDismiss: (BoardWriteRow) -> Void = { _ in }

    private var isOpen: Bool { folds?.isGroupOpen(node.id) ?? true }

    var body: some View {
        VStack(alignment: .leading, spacing: Spacing.regular) {
            card
            if let caption = node.caption {
                BoardWriteCaption(
                    state: caption.state,
                    onApplyAnyway: { caption.row.map(onApplyAnyway) },
                    onDismiss: { caption.row.map(onDismiss) }
                )
                .buttonStyle(.borderless)
                .padding(.horizontal, Spacing.small)
            }
            if node.hasDisclosure, isOpen {
                VStack(alignment: .leading, spacing: Spacing.regular) {
                    ForEach(node.children) {
                        Self(node: $0, folds: folds, onToggle: onToggle, onApplyAnyway: onApplyAnyway, onDismiss: onDismiss)
                    }
                }
                .padding(.leading, Spacing.large)
            }
        }
    }

    private var foldable: Bool { node.hasDisclosure && folds != nil }

    /// Every card, nested ones too, is a scroll target of its own (`BoardView.scrollToOpened`), not its subtree.
    @ViewBuilder
    private var card: some View {
        if node.opensDetail {
            RouteLink(BoardTargetRoute(id: node.id)) { cardBody }
                .buttonStyle(.plain)
                .overlay(alignment: .trailing) { chevron }
                .selectedRow(env.navigation.isOpen(BoardTargetRoute(id: node.id), in: .workbench))
                .id(WorkbenchRowAnchor.target(node.id))
        } else {
            cardBody
        }
    }

    /// The chevron lies over the card's trailing edge, so a group is as
    /// wide as its lane's other cards.
    private var cardBody: some View {
        BoardCard(model: node.card, isDimmed: node.isDimmed, trailingReserve: foldable ? PhoneMetrics.minTouch - Spacing.large : 0)
    }

    @ViewBuilder
    private var chevron: some View {
        if foldable {
            Button {
                onToggle(node.id)
            } label: {
                Image(systemName: isOpen ? "chevron.down" : "chevron.right")
                    .font(TypeScale.meta)
                    .foregroundStyle(.secondary)
                    .frame(width: PhoneMetrics.minTouch, height: PhoneMetrics.minTouch)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(isOpen ? "Collapse sub-targets" : "Expand sub-targets")
        }
    }
}

/// A board's filter and search kept for a fold (`AppNavigation.workbenchBoards`); nil = the opening filter.
struct BoardMemory: Equatable {
    var filter: BoardFilter?
    var query: String
}
