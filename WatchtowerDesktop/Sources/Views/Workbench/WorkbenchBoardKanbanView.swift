import SwiftUI
import WatchtowerCore

/// The Board pane's kanban mode: leaf targets in status columns, either one
/// lane per top-level group under a totals row ("Lanes: By group", spec
/// 2026-10-06 Part 2) or the flat columns ("Lanes: None"). Clicking a card
/// selects it (the detail pane is shared with the list mode); dragging a card
/// to another column sets its status (and, on a defined board column, its
/// column — board #267) through the same writer the status menu uses. The
/// menu stays the keyboard/accessibility path. The columns are edited in
/// Project setup (#2731 §4.3); the headers here only read them.
struct WorkbenchBoardKanbanView: View {
    let board: WorkbenchBoardKanban
    /// For the cards' context menu (copy the number, Move to…) and the
    /// lanes' fold state.
    let vm: WorkbenchBoardViewModel
    let selectedTargetID: Int?
    let onSelect: (Int) -> Void
    /// A lane header double-click: enter that group (spec 2026-10-06 Part 4).
    let onEnter: (Int) -> Void
    /// The lane header's VoiceOver Open Group: enter that group, the panel
    /// left as it is — no first click opened it.
    let onOpenGroup: (Int) -> Void
    /// Returns whether the card moved.
    let onMove: (_ targetID: Int, _ column: WorkbenchBoardKanban.Column) -> Bool

    var body: some View {
        switch vm.kanbanLayout {
        case .columns: columns
        case .lanes: lanes
        }
    }

    private var columns: some View {
        VStack(alignment: .leading, spacing: 0) {
            ScrollView(.horizontal) {
                HStack(alignment: .top, spacing: WorkbenchBoardKanbanLayout.spacing) {
                    ForEach(board.columns) { column in
                        WorkbenchBoardKanbanColumnView(
                            column: column,
                            vm: vm,
                            selectedTargetID: selectedTargetID,
                            onSelect: onSelect
                        ) { id, column in
                            // Only this board's own cards move; see showsCard.
                            board.showsCard(id) && onMove(id, column)
                        }
                    }
                }
                .padding(Spacing.cozy)
                .frame(maxHeight: .infinity, alignment: .top)
            }
        }
    }

    private var lanes: some View {
        let folded = vm.foldedLaneIDs(in: board.lanes)
        return ScrollView([.horizontal, .vertical]) {
            LazyVStack(alignment: .leading, spacing: 12, pinnedViews: [.sectionHeaders]) {
                Section {
                    if board.lanes.isEmpty {
                        Text(WorkbenchBoardSearch(vm.searchText) == nil
                             ? vm.emptyBoardText
                             : "No targets match the search.")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                            .padding(.horizontal, 4)
                    }
                    ForEach(board.lanes) { lane in
                        WorkbenchBoardKanbanLaneView(
                            lane: lane,
                            columnCount: board.columns.count,
                            isFolded: folded.contains(lane.id),
                            isDoneUnfolded: vm.unfoldedDoneLanes.contains(lane.id),
                            entersGroup: WorkbenchBoardKanban.entersGroup(lane, scopeID: board.scopeID),
                            showsWorkOn: WorkbenchBoardKanban.showsWorkOn(lane, scopeID: board.scopeID),
                            vm: vm,
                            selectedTargetID: selectedTargetID,
                            onSelect: onSelect,
                            onEnter: onEnter,
                            onOpenGroup: onOpenGroup
                        ) { id, column in
                            // A card moves only within its own lane; one of
                            // another lane is refused with a reason.
                            guard lane.showsCard(id) else {
                                if board.lanes.contains(where: { $0.showsCard(id) }) { vm.refuseCrossLaneDrop() }
                                return false
                            }
                            return onMove(id, column)
                        }
                    }
                } header: {
                    totals
                }
            }
            .padding(10)
        }
    }

    /// The column titles and, per column, the cards over the lanes shown —
    /// a folded lane's and a folded Done's included.
    private var totals: some View {
        VStack(alignment: .leading, spacing: Spacing.small) {
            HStack(spacing: WorkbenchBoardKanbanLayout.spacing) {
                ForEach(board.columns) { column in
                    WorkbenchBoardColumnHeader(column: column, count: board.totals[column.key] ?? 0, vm: vm)
                        .padding(.horizontal, Spacing.cozy)
                        .frame(width: WorkbenchBoardKanbanLayout.columnWidth)
                }
            }
        }
        .padding(.vertical, Spacing.compact)
        .background(Color(nsColor: .windowBackgroundColor))
    }
}

/// A column's header: its title and, on the kanban, its count; a defined
/// column named apart from its status carries the status's label under it,
/// and its description as the tooltip (board #267). Without a count it is
/// a row of Project setup's Board section, where the columns are edited
/// (#2731 §4.3, #713 AI-14 §1): its menu on right-click and on the `…`, the
/// title as an inline field in rename mode.
struct WorkbenchBoardColumnHeader: View {
    let column: WorkbenchBoardKanban.Column
    /// nil: the editing row of Project setup.
    let count: Int?
    let vm: WorkbenchBoardViewModel

    @State private var editsDescription = false
    /// Delete Column on a column with cards: its id and "N cards move to …".
    @State private var pendingDelete: (id: Int64, notice: String)?

    var body: some View {
        let editable = count == nil && WorkbenchBoardColumnMenu.isEditable(column)
        VStack(alignment: .leading, spacing: 1) {
            HStack {
                if editable, vm.renamingColumnKey == column.key {
                    WorkbenchBoardColumnTitleField(column: column, vm: vm)
                } else {
                    Text(column.title)
                        .font(.subheadline.weight(.semibold))
                        .lineLimit(1)
                }
                if let count {
                    Text("\(count)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
                Spacer()
                if editable {
                    Menu { menu } label: { Image(systemName: "ellipsis") }
                        .menuStyle(.button)
                        .buttonStyle(.kitQuiet)
                        .menuIndicator(.hidden)
                        .fixedSize()
                        .help("Edit this column")
                        .accessibilityLabel("Edit column \(column.title)")
                }
            }
            if count == nil {
                let caption = Self.setupCaption(column, hidden: vm.boardColumns.isHidden(column.status))
                if !caption.isEmpty {
                    Text(caption)
                        .font(.caption)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
            } else if let category = column.categoryLabel {
                Text(category)
                    .font(.caption2)
                    .foregroundStyle(.secondary)
            }
        }
        .help(column.description)
        .contentShape(Rectangle())
        .contextMenu { if editable { menu } }
        .popover(isPresented: $editsDescription, arrowEdge: .bottom) {
            WorkbenchBoardColumnDescriptionEditor(column: column, vm: vm) { editsDescription = false }
                .popoverSurface()
        }
        .alert(
            "Delete \(column.title)?",
            isPresented: Binding(get: { pendingDelete != nil }, set: { if !$0 { pendingDelete = nil } }),
            presenting: pendingDelete
        ) { pending in
            Button("Delete", role: .destructive) { delete(pending.id) }
            Button("Cancel", role: .cancel) {}
        } message: { pending in
            Text(pending.notice)
        }
    }

    /// The line under a Project setup row (#2731 §4.3): a defined column's
    /// status, "hidden" for a hidden status, then the description.
    static func setupCaption(_ column: WorkbenchBoardKanban.Column, hidden: Bool) -> String {
        var parts: [String] = []
        if column.columnID != nil { parts.append(WorkbenchBoardCard.statusLabel(column.status)) }
        if hidden { parts.append("hidden") }
        if !column.description.isEmpty { parts.append(column.description) }
        return parts.joined(separator: " · ")
    }

    private var menu: some View {
        WorkbenchBoardColumnMenu(
            column: column, vm: vm,
            onDescription: { editsDescription = true },
            onDelete: { id in
                if let notice = vm.columnDeleteNotice(id) {
                    pendingDelete = (id, notice)
                } else {
                    delete(id)
                }
            }
        )
    }

    private func delete(_ id: Int64) {
        Task { await vm.editColumns { $0.deleteColumn(id); return nil } }
    }
}

/// Shared column geometry, so the lanes line up under the totals row.
private enum WorkbenchBoardKanbanLayout {
    static let columnWidth: CGFloat = 250
    static let spacing: CGFloat = 10

    static func width(columns: Int) -> CGFloat {
        CGFloat(columns) * columnWidth + CGFloat(max(columns - 1, 0)) * spacing
    }
}

/// One lane: a header (fold chevron, `#id`, title, progress, status, and on
/// a group's lane Work on It — not on the scope's own Tasks lane nor on No
/// group) over the board's columns filled with this lane's
/// cards. Clicking the header opens the group in the panel, a double-click
/// enters it; the chevron folds the lane.
private struct WorkbenchBoardKanbanLaneView: View {
    let lane: WorkbenchBoardKanban.Lane
    let columnCount: Int
    let isFolded: Bool
    let isDoneUnfolded: Bool
    /// A double-click enters the lane's group: not for No group, nor for
    /// the scope's own Tasks lane.
    let entersGroup: Bool
    /// The header offers Work on It: a group's lane only
    /// (`WorkbenchBoardKanban.showsWorkOn`).
    let showsWorkOn: Bool
    let vm: WorkbenchBoardViewModel
    let selectedTargetID: Int?
    let onSelect: (Int) -> Void
    let onEnter: (Int) -> Void
    let onOpenGroup: (Int) -> Void
    let onMove: (_ targetID: Int, _ column: WorkbenchBoardKanban.Column) -> Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            header
            if !isFolded {
                // Judged with the Done fold closed, as Core keeps the lane;
                // the fold's own link stays, so its done cards are one click away.
                if !lane.hasVisibleCards, !isDoneUnfolded {
                    HStack(spacing: 12) {
                        Text("No open tasks")
                            .font(.callout)
                            .foregroundStyle(.secondary)
                        if lane.doneFolded, lane.doneCount > 0 {
                            Button("✓ \(lane.doneCount) done — show") { vm.toggleLaneDone(lane.id) }
                                .buttonStyle(.link)
                                .font(.caption)
                        }
                    }
                    .padding(.leading, WorkbenchBoardChevron.zoneWidth)
                } else {
                    HStack(alignment: .top, spacing: WorkbenchBoardKanbanLayout.spacing) {
                        ForEach(lane.columns) { column in
                            WorkbenchBoardKanbanLaneCellView(
                                lane: lane,
                                column: column,
                                isDoneUnfolded: isDoneUnfolded,
                                vm: vm,
                                selectedTargetID: selectedTargetID,
                                onSelect: onSelect,
                                onMove: onMove
                            )
                        }
                    }
                    // Every cell as tall as the lane's tallest: an empty
                    // column is a drop target over the whole lane height.
                    .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    private var header: some View {
        HStack(spacing: 8) {
            Button { vm.toggleLane(lane.id) } label: {
                Image(systemName: isFolded ? "chevron.right" : "chevron.down")
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: WorkbenchBoardChevron.zoneWidth, height: 20)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(isFolded ? "Show this lane" : "Fold this lane")
            .accessibilityLabel(isFolded ? "Show lane" : "Fold lane")
            .accessibilityValue(isFolded ? "Folded" : "Expanded")
            summary
            // Beside `summary`, not inside it: its tap and simultaneous
            // double-tap would also fire on a click here, and VoiceOver
            // would merge the button into the header's combined element.
            // Right after the status chip; the header's free space past it
            // is `clickLayer`, so it never stretches to the trailing edge.
            if showsWorkOn, let root = lane.root {
                WorkOnTargetButton(target: root.target, compact: true, isVisible: true)
            }
        }
        .padding(.vertical, 4)
        .padding(.trailing, 10)
        .frame(width: WorkbenchBoardKanbanLayout.width(columns: columnCount), alignment: .leading)
        .background { clickLayer }
        .background(Color.primary.opacity(0.06), in: RoundedRectangle(cornerRadius: 8))
    }

    /// The header's empty space (past the button, the padding) clicks like
    /// `summary`. A background, not an ancestor: a hit lands here only
    /// where no header view sits in front, so the chevron and Work on It
    /// buttons never fire it. Hidden from VoiceOver — `summary` carries the
    /// same actions.
    @ViewBuilder
    private var clickLayer: some View {
        if let root = lane.root {
            clicks(Color.clear.contentShape(Rectangle()), id: root.target.id)
                .accessibilityHidden(true)
        }
    }

    /// A click opens the target in the panel, a double-click enters the
    /// group (a group lane only). Simultaneous, not `onTapGesture(count: 2)`
    /// ahead of the single tap: that would hold every single click until the
    /// double-click interval passed.
    private func clicks(_ view: some View, id: Int) -> some View {
        view
            .onTapGesture { vm.select(id) }
            .simultaneousGesture(TapGesture(count: 2).onEnded { if entersGroup { onEnter(id) } })
    }

    /// Everything right of the chevron; for a group lane a click opens the
    /// group in the panel, a double-click enters it. Both are actions for
    /// VoiceOver too.
    @ViewBuilder
    private var summary: some View {
        let content = HStack(spacing: 8) {
            if let root = lane.root {
                Text(WorkbenchTargetNumber.label(root.target.id))
                    .font(.caption.monospacedDigit())
                    .foregroundStyle(.secondary)
            }
            Text(lane.title.isEmpty ? "Untitled" : lane.title)
                .font(.callout.weight(.semibold))
                .lineLimit(1)
            progress
            if let root = lane.root {
                Chip(
                    text: WorkbenchBoardCard.statusLabel(root.target.status),
                    color: Tone.status(root.target.statusColor)
                )
            }
        }
        if let root = lane.root {
            let id = root.target.id
            clicks(content.contentShape(Rectangle()), id: id)
                .accessibilityElement(children: .combine)
                .accessibilityAddTraits(.isButton)
                .accessibilityAction { vm.select(id) }
                .accessibilityActions {
                    if entersGroup {
                        Button("Open Group") { onOpenGroup(id) }
                    }
                }
                .help(entersGroup
                      ? "Open \(WorkbenchTargetNumber.label(id)); double-click to show only this group"
                      : "Open \(WorkbenchTargetNumber.label(id))")
        } else {
            content
        }
    }

    private var progress: some View {
        let progress = lane.progress
        return WorkbenchCompactProgress(done: progress.done, total: progress.total,
                                        label: "\(progress.done)/\(progress.total)", barWidth: 80)
        .help("Tasks done in this group")
    }
}

/// One column of a lane: its cards, no title (the totals row has it), and in
/// Done the per-lane fold.
private struct WorkbenchBoardKanbanLaneCellView: View {
    let lane: WorkbenchBoardKanban.Lane
    let column: WorkbenchBoardKanban.Column
    let isDoneUnfolded: Bool
    let vm: WorkbenchBoardViewModel
    let selectedTargetID: Int?
    let onSelect: (Int) -> Void
    let onMove: (_ targetID: Int, _ column: WorkbenchBoardKanban.Column) -> Bool

    @State private var isTargeted = false

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            WorkbenchBoardKanbanCards(
                cards: lane.cards(column, unfolded: isDoneUnfolded),
                vm: vm,
                selectedTargetID: selectedTargetID,
                onSelect: onSelect
            )
            if column.status == "done", lane.doneFolded, lane.doneCount > 0 {
                Button(isDoneUnfolded ? "Hide done" : "✓ \(lane.doneCount) done — show") {
                    vm.toggleLaneDone(lane.id)
                }
                .buttonStyle(.link)
                .font(.caption)
                .padding(.horizontal, 4)
            }
        }
        .padding(8)
        .frame(width: WorkbenchBoardKanbanLayout.columnWidth, alignment: .topLeading)
        .frame(minHeight: 44, maxHeight: .infinity, alignment: .top)
        .background(
            RoundedRectangle(cornerRadius: 10)
                .fill(isTargeted ? Color.accentColor.opacity(0.12) : Color.primary.opacity(0.04))
        )
        .overlay(
            RoundedRectangle(cornerRadius: 10)
                .strokeBorder(isTargeted ? Color.accentColor : .clear, lineWidth: 1.5)
        )
        .modifier(DropTarget(column: column, isTargeted: $isTargeted, onMove: onMove))
    }
}

private struct WorkbenchBoardKanbanColumnView: View {
    let column: WorkbenchBoardKanban.Column
    let vm: WorkbenchBoardViewModel
    let selectedTargetID: Int?
    let onSelect: (Int) -> Void
    let onMove: (_ targetID: Int, _ column: WorkbenchBoardKanban.Column) -> Bool

    @State private var isTargeted = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            WorkbenchBoardColumnHeader(column: column, count: column.cards.count + column.hiddenCount, vm: vm)
                .padding(.horizontal, 10)
                .padding(.vertical, 8)
            ScrollView(.vertical) {
                LazyVStack(alignment: .leading, spacing: 6) {
                    WorkbenchBoardKanbanCards(
                        cards: column.cards, vm: vm, selectedTargetID: selectedTargetID, onSelect: onSelect
                    )
                    if column.hiddenCount > 0 {
                        Text("\(column.hiddenCount) more")
                            .font(.caption)
                            .foregroundStyle(.secondary)
                            .help("Turn on Show done to see every done target")
                            .padding(.horizontal, 4)
                    }
                }
                .padding(.horizontal, 8)
                .padding(.bottom, 8)
            }
        }
        .frame(width: WorkbenchBoardKanbanLayout.columnWidth)
        .frame(maxHeight: .infinity, alignment: .top)
        .background(
            RoundedRectangle(cornerRadius: 10)
                .fill(isTargeted ? Color.accentColor.opacity(0.12) : Color.primary.opacity(0.04))
        )
        .overlay(
            RoundedRectangle(cornerRadius: 10)
                .strokeBorder(isTargeted ? Color.accentColor : .clear, lineWidth: 1.5)
        )
        .modifier(DropTarget(column: column, isTargeted: $isTargeted, onMove: onMove))
    }
}

/// A column's cards, title and breadcrumb wrapped in full.
private struct WorkbenchBoardKanbanCards: View {
    let cards: [WorkbenchBoardKanban.Card]
    let vm: WorkbenchBoardViewModel
    let selectedTargetID: Int?
    let onSelect: (Int) -> Void

    var body: some View {
        ForEach(cards) { card in
            WorkbenchBoardCardView(
                row: card.row,
                isSelected: selectedTargetID == card.id,
                isCollapsed: false,
                caption: card.breadcrumb.isEmpty ? nil : card.breadcrumb,
                wrapsText: true,
                folders: vm.folders,
                onToggle: {},
                trailing: { hovering in
                    WorkOnTargetButton(target: card.row.node.target, compact: true,
                                       isVisible: hovering || selectedTargetID == card.id)
                }
            )
            .onTapGesture { onSelect(card.id) }
            .contextMenu { WorkbenchTargetMenu(target: card.row.node.target, vm: vm) }
            .draggable(String(card.id))
        }
    }
}

/// A column takes drops only when it stands for one status (not Other); a
/// drop writes the column's status and its defined column, if any.
private struct DropTarget: ViewModifier {
    let column: WorkbenchBoardKanban.Column
    @Binding var isTargeted: Bool
    let onMove: (_ targetID: Int, _ column: WorkbenchBoardKanban.Column) -> Bool

    func body(content: Content) -> some View {
        if column.acceptsDrops {
            content.dropDestination(for: String.self) { items, _ in
                // Every id is attempted; the drop succeeds if any moved.
                let moved = items.compactMap(Int.init).filter { onMove($0, column) }
                return !moved.isEmpty
            } isTargeted: { isTargeted = $0 }
        } else {
            content
        }
    }
}
