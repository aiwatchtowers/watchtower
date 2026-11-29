import SwiftUI
import WatchtowerCore
import WatchtowerInterface

/// The Inbox's list panel (Inbox redesign spec §2, mockup §1), in the
/// Workbench sessions panel's style: "Inbox ⌄ <filter>" and "+", then
/// "Waiting for you (N)" as the ask stack (the selected row with its
/// buttons), Today as session rows, and Earlier folded ("Earlier ▸ N").
/// Groups, counts and rows are `InboxListModel`'s (Go's); nothing here
/// re-derives them. A click selects a row and marks its card read; the
/// automatic selection (`ActionStripViewModel.autoSelect`) never does.
struct InboxListPanel: View {
    let vm: ActionStripViewModel
    /// The moment the rows' times are told from; nil is now (design shots fix it).
    var now: Date?
    var showsCheatSheetButton = true
    var onCheatSheet: () -> Void = {}
    var onNewAutomation: () -> Void = {}
    var onOpenAux: (InboxAuxPane) -> Void = { _ in }
    var onCardAction: (InboxCardCommand) -> Void = { _ in }
    /// Needs approval's note's button (Turn On, Run History).
    var onApprovalsNote: () -> Void = {}
    /// Under the empty list (the cheat sheet, the missing owner's line).
    var emptyExtra: AnyView?
    /// A row was clicked (the pane closes what the header opened).
    var onSelect: () -> Void = {}

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            InboxListSwitcher(
                vm: vm, showsCheatSheetButton: showsCheatSheetButton, onCheatSheet: onCheatSheet,
                onNewAutomation: onNewAutomation, onOpenAux: onOpenAux)
            ScrollView {
                VStack(alignment: .leading, spacing: Spacing.tight) {
                    if vm.listFilter == .needsApproval, let note = vm.approvalsNoteContent {
                        NeedsApprovalNote(content: note, onPress: onApprovalsNote)
                            .padding(.horizontal, Spacing.regular)
                    }
                    let model = vm.listModel
                    ForEach(model?.groups ?? [], id: \.group) { group in
                        groupView(group)
                    }
                    if model?.groups.isEmpty ?? true {
                        empty
                    }
                }
                .padding(.bottom, Spacing.regular)
            }
        }
        .onAppear { vm.autoSelect() }
        .accessibilityIdentifier("inbox.listPanel")
    }

    @ViewBuilder
    private func groupView(_ group: InboxListGroup) -> some View {
        switch group.group {
        case .waiting:
            groupTitle("\(group.title) (\(group.count))")
            waitingRows(group)
        case .earlier:
            PanelFoldButton(title: group.title, count: group.count, isFolded: vm.earlierFolded,
                            help: vm.earlierFolded ? "Show the earlier cards" : "Hide the earlier cards") {
                vm.earlierFolded.toggle()
            }
            .padding(.horizontal, Spacing.medium)
            .padding(.top, Spacing.regular)
            if !vm.earlierFolded {
                sessionRows(group)
            }
        default:
            HStack {
                groupTitle(group.title).textCase(.uppercase)
                Spacer(minLength: 0)
                Text("\(group.count)")
                    .font(.caption2)
                    .foregroundStyle(.secondary)
                    .monospacedDigit()
                    .padding(.trailing, Spacing.medium)
            }
            sessionRows(group)
        }
    }

    private func groupTitle(_ text: String) -> some View {
        Text(text)
            .font(.caption.weight(.semibold))
            .foregroundStyle(.secondary)
            .padding(.horizontal, Spacing.medium)
            .padding(.top, Spacing.regular)
            .accessibilityAddTraits(.isHeader)
    }

    /// The waiting rows, each card's "▸ N more threads" after its last shown
    /// row (P3a); an open fold keeps its "▾" to fold the rows again.
    @ViewBuilder
    private func waitingRows(_ group: InboxListGroup) -> some View {
        let entries = group.entries
        ForEach(Array(entries.enumerated()), id: \.element.id) { index, entry in
            InboxWaitingRow(vm: vm, entry: entry, isSelected: vm.selectedEntryID == entry.id,
                            onCardAction: onCardAction) { select(entry) }
            if index == entries.count - 1 || entries[index + 1].cardID != entry.cardID {
                threadFold(entry.cardID, group: group)
            }
        }
    }

    @ViewBuilder
    private func threadFold(_ cardID: String, group: InboxListGroup) -> some View {
        let shown = group.entries.filter { $0.cardID == cardID && $0.refKey != nil }.count
        if let fold = group.folds.first(where: { $0.cardID == cardID }) {
            foldButton(cardID, hidden: fold.hidden, isFolded: true)
        } else if vm.expandedThreadFolds.contains(cardID), shown > InboxListModel.threadRowsShown {
            foldButton(cardID, hidden: shown - InboxListModel.threadRowsShown, isFolded: false)
        }
    }

    private func foldButton(_ cardID: String, hidden: Int, isFolded: Bool) -> some View {
        PanelFoldButton(title: "", count: hidden, unit: hidden == 1 ? "more thread" : "more threads",
                        isFolded: isFolded, help: isFolded ? "Show every thread" : "Show fewer threads") {
            vm.toggleThreadFold(cardID)
        }
        .padding(.leading, PanelAskRow<EmptyView, EmptyView, EmptyModifier>.actionsIndent + Spacing.small)
    }

    private func sessionRows(_ group: InboxListGroup) -> some View {
        ForEach(group.entries) { entry in
            InboxSessionRow(vm: vm, entry: entry, isSelected: vm.selectedEntryID == entry.id,
                            onCardAction: onCardAction) { select(entry) }
        }
    }

    @ViewBuilder
    private var empty: some View {
        if vm.towerFeed != nil {
            Text("Nothing here")
                .font(.callout)
                .foregroundStyle(.secondary)
                .frame(maxWidth: .infinity)
                .padding(.top, Spacing.wide)
                .accessibilityIdentifier("inbox.emptyList")
        }
        if let emptyExtra { emptyExtra }
    }

    private func select(_ entry: InboxListEntry) {
        onSelect()
        Task { await vm.selectListEntry(entry.id, byOwner: true) }
    }
}
